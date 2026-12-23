package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/progamesigner/skirnir/internal/huginn"
	"github.com/progamesigner/skirnir/internal/proc"
)

const (
	inbox  = "inputs"
	outbox = "outbox"
	// Where a file Huginn would not take goes, so a later turn does not send it again.
	undelivered = "undelivered"
	tries       = 3
	firstPause  = time.Second
	// How many undelivered files the answer names.
	named = 10
)

// Huginn's limit for one file; tests lower it.
var largest int64 = 20 << 20

// How long fetching all of a run's inputs may take.
var fetchLimit = 10 * time.Minute

func init() {
	// NOTE: Go's own table lacks these; a system's mime.types may differ
	for ext, kind := range map[string]string{".md": "text/markdown", ".txt": "text/plain", ".csv": "text/csv"} {
		_ = mime.AddExtensionType(ext, kind)
	}
}

// AskForFiles tells a new session where to leave the files it hands back.
const AskForFiles = "To hand files back, put them in " + outbox + "/ in the working directory; " +
	"each is delivered when the turn ends."

// inputError says an input file of the run could not be fetched.
type inputError struct {
	message string
	// Huginn may still send it to a later attempt.
	again bool
}

func (e *inputError) Error() string { return e.message }

// pause lets tests skip the waits between tries.
var retryPause = firstPause

// receive fetches the run's input files into the inbox and says where they are for the prompt.
// Every path goes through an os.Root, so a link the run left cannot lead outside its workspace.
func receive(ctx context.Context, client *huginn.Client, claim *huginn.Claim, cwd string, owner *proc.User) (string, error) {
	root, err := os.OpenRoot(cwd)
	if err != nil {
		return "", err
	}
	defer root.Close()
	// NOTE: there before the harness starts, so the agent need not be allowed to make it
	if err := mkdir(root, outbox, owner); err != nil {
		return "", err
	}
	if len(claim.Run.Inputs) == 0 {
		return "", nil
	}
	if err := mkdir(root, inbox, owner); err != nil {
		return "", err
	}
	var names, listed []string
	for i, input := range claim.Run.Inputs {
		fallback := fmt.Sprintf("input-%d%s", i+1, suffix(input.MIME))
		name := inboxName(input.Name, fallback, names)
		wait := retryPause
		for try := 1; ; try++ {
			err := fetch(ctx, client, claim, root, input.Blob, path.Join(inbox, name), owner)
			if err == nil {
				break
			}
			var refused *huginn.RefusedError
			var local *fs.PathError
			again := !errors.As(err, &refused) && !errors.As(err, &local)
			switch {
			case errors.Is(err, huginn.ErrMissingBlob):
				return "", &inputError{name + " is no longer in Huginn", false}
			case errors.Is(err, huginn.ErrLost), ctx.Err() != nil:
				return "", err
			case !again || try == tries:
				return "", &inputError{fmt.Sprintf("fetching %s failed: %v", name, err), again}
			}
			if !sleep(ctx, wait) {
				return "", ctx.Err()
			}
			wait *= 2
		}
		names = append(names, name)
		listed = append(listed, fmt.Sprintf("%s (%s, %d bytes)", name, input.MIME, input.Size))
	}
	return fmt.Sprintf("The files for this run are in %s/ in the working directory: %s.",
		inbox, strings.Join(listed, ", ")), nil
}

func fetch(ctx context.Context, client *huginn.Client, claim *huginn.Claim, root *os.Root, blob, name string, owner *proc.User) error {
	// NOTE: a new file, so a link a run left in its place never takes the write elsewhere
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if owner != nil {
		err = file.Chown(int(owner.UID), int(owner.GID))
	}
	if err == nil {
		err = client.Fetch(ctx, claim, blob, file)
	}
	if closed := file.Close(); err == nil {
		err = closed
	}
	return err
}

func mkdir(root *os.Root, name string, owner *proc.User) error {
	if err := root.Mkdir(name, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if owner != nil {
		return root.Lchown(name, int(owner.UID), int(owner.GID))
	}
	return nil
}

// deliver uploads each file in the outbox and removes it; those Huginn refuses are set aside.
// It answers the names of the files Huginn did not take.
func deliver(ctx context.Context, client *huginn.Client, claim *huginn.Claim, cwd string, owner *proc.User, log *slog.Logger) (missed []string, err error) {
	root, err := os.OpenRoot(cwd)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	miss := func(name string) { missed = append(missed, strings.TrimPrefix(name, outbox+"/")) }
	var files []string
	// NOTE: only regular files; a link is never followed, whatever it points at
	_ = fs.WalkDir(root.FS(), outbox, func(name string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			log.Warn("a directory in the outbox cannot be read", "directory", name, "error", err)
			miss(name)
		case err == nil && entry.Type().IsRegular():
			files = append(files, name)
		}
		return nil
	})
	for i, name := range files {
		delivered, err := deliverOne(ctx, client, claim, root, name, owner, log)
		if err != nil {
			for _, left := range files[i:] {
				miss(left)
			}
			return missed, err
		}
		if delivered {
			err = root.Remove(name)
		} else {
			miss(name)
			err = setAside(root, name, owner)
		}
		if err != nil {
			log.Warn("a file cannot leave the outbox", "file", name, "error", err)
		}
	}
	return missed, nil
}

// notDelivered tells the person which files did not come with the answer.
func notDelivered(names []string) string {
	more := ""
	if over := len(names) - named; over > 0 {
		names, more = names[:named], fmt.Sprintf(" and %d more", over)
	}
	return "These files were not delivered: " + strings.Join(names, ", ") + more + "."
}

// deliverOne uploads one file and answers whether Huginn took it.
func deliverOne(ctx context.Context, client *huginn.Client, claim *huginn.Claim, root *os.Root, name string, owner *proc.User, log *slog.Logger) (bool, error) {
	base := path.Base(name)
	kind, _, _ := strings.Cut(mime.TypeByExtension(path.Ext(base)), ";")
	if kind == "" {
		kind = "application/octet-stream"
	}
	wait := retryPause
	for try := 1; ; try++ {
		// NOTE: as root, only the run's own file; a link to another must not upload that one
		file, info, err := proc.OpenRegular(root, name, owner)
		if err != nil {
			// NOTE: a file the run left unreadable must not fail every later run here
			log.Warn("a file in the outbox cannot be read", "file", name, "error", err)
			return false, nil
		}
		if info.Size() > largest {
			_ = file.Close()
			log.Warn("a file in the outbox is larger than Huginn takes", "file", name, "size", info.Size())
			return false, nil
		}
		err = client.Attach(ctx, claim, file, info.Size(), kind, base)
		_ = file.Close()
		var refused *huginn.RefusedError
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, huginn.ErrLost), ctx.Err() != nil:
			return false, err
		case errors.As(err, &refused) || try == tries:
			log.Warn("Huginn did not take a file", "file", name, "error", err)
			return false, nil
		}
		log.Warn("delivering a file failed", "file", name, "error", err)
		if !sleep(ctx, wait) {
			return false, ctx.Err()
		}
		wait *= 2
	}
}

// setAside moves the file where the outbox's next reading will not find it, keeping others.
func setAside(root *os.Root, name string, owner *proc.User) error {
	relative := strings.TrimPrefix(name, outbox+"/")
	place := path.Join(undelivered, relative)
	stem, ext := strings.TrimSuffix(place, path.Ext(place)), path.Ext(place)
	for number := 2; ; number++ {
		_, err := root.Lstat(place)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		// NOTE: what the run left there may refuse every name, not just this one
		if err != nil {
			return err
		}
		place = fmt.Sprintf("%s-%d%s", stem, number, ext)
	}
	// NOTE: each directory made here is the run's, so later turns can tidy it
	dir := ""
	for _, part := range strings.Split(path.Dir(place), "/") {
		dir = path.Join(dir, part)
		if err := mkdir(root, dir, owner); err != nil {
			return err
		}
	}
	return root.Rename(name, place)
}

// inboxName is a file name of its own in the inbox that every OS takes, with no way out of it.
func inboxName(name *string, fallback string, taken []string) string {
	base := ""
	if name != nil {
		base = safeName(*name)
	}
	if base == "" {
		base = fallback
	}
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	candidate := base
	// NOTE: macOS and Windows take names that differ only in case for one file
	same := func(name string) bool { return strings.EqualFold(name, candidate) }
	for number := 2; slices.ContainsFunc(taken, same); number++ {
		candidate = fmt.Sprintf("%s-%d%s", stem, number, ext)
	}
	return candidate
}

func suffix(kind string) string {
	if extensions, err := mime.ExtensionsByType(kind); err == nil && len(extensions) > 0 {
		return extensions[0]
	}
	return ""
}

// Device names Windows reserves whatever the extension.
var reserved = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9¹²³]|lpt[0-9¹²³])(\.|$)`)

const longestName = 200

// safeName is the last part of name with what Windows, macOS or Linux refuse replaced.
func safeName(name string) string {
	name = strings.ToValidUTF8(name, "_")
	name = name[strings.LastIndexAny(name, "/\\")+1:]
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimRight(strings.TrimLeft(name, ". "), ". ")
	if reserved.MatchString(name) {
		name = "_" + name
	}
	if len(name) > longestName {
		ext := path.Ext(name)
		if len(ext) > longestName/4 {
			ext = ""
		}
		stem := strings.TrimSuffix(name, ext)
		cut := longestName - len(ext)
		for !utf8.RuneStart(stem[cut]) {
			cut--
		}
		name = strings.TrimRight(stem[:cut], ". ") + ext
	}
	return name
}

// sleep waits, answering false when the context ends first.
func sleep(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// receiveInputs is receive, unless a test breaks it.
var receiveInputs = receive
