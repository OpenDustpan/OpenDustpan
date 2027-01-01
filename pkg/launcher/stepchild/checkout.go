package stepchild

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/launcher/internal/checkout"
	"opendustpan.org/opendustpan/pkg/launcher/internal/gitpack"
)

// Limits of the operation checkout.
const (
	// MaxCheckout is the longest time of the operation checkout. It is the time that
	// a launcher has for the download and the checkout together.
	MaxCheckout = 10 * time.Minute
	// MaxCheckoutAnswer is the largest answer of the operation checkout.
	MaxCheckoutAnswer = 64 << 10
	// MaxCheckoutReason is the longest reason of an answer.
	MaxCheckoutReason = 1024
	// maxCheckoutInput is the largest input of the operation checkout.
	maxCheckoutInput = 16 << 10
)

// The descriptors that the operation checkout inherits.
const (
	fdPack  = 3
	fdSpool = 4
)

// The results of the operation checkout.
const (
	CheckoutOK       = "ok"
	CheckoutCorrupt  = "corrupt"
	CheckoutTooLarge = "too-large"
	CheckoutNotEmpty = "not-empty"
	CheckoutFailed   = "failed"
)

// ErrNoCode reports a commit with no files in the directory of the code location.
var ErrNoCode = errors.New("the directory of the code location is not in the source")

// ErrOutputTaken reports a commit with an entry at the path of an output of the plan.
var ErrOutputTaken = errors.New("the code has an entry at the path of an output of the plan")

// errEmptyCode is the cause for a directory with no entry.
var errEmptyCode = errors.New("the directory has no files, and the files of a submodule are not in the source")

// ErrCheckout reports an input of the operation checkout that is not valid.
var ErrCheckout = errors.New("the input of the checkout is not valid")

// CheckoutLimits bounds the work, the memory and the disk space of a checkout. A source
// above a limit is refused. A limit of 0 allows nothing.
type CheckoutLimits struct {
	// Pack is the size of the pack in bytes.
	Pack int64 `json:"pack"`
	// Bytes is the sum of the sizes of the files and links in bytes. The sum of
	// all objects of the pack after decompression has the same limit.
	Bytes int64 `json:"bytes"`
	// Entries is the number of files, links and directories.
	Entries int `json:"entries"`
	// Objects is the number of objects of the pack.
	Objects int `json:"objects"`
	// Delta is the size of the largest object that takes part in a delta, in
	// bytes.
	Delta int64 `json:"delta"`
	// Tree is the size of the largest tree object in bytes.
	Tree int64 `json:"tree"`
}

// DefaultCheckoutLimits returns the limits of a checkout, which are also the largest ones.
func DefaultCheckoutLimits() CheckoutLimits { return CheckoutLimits(checkout.DefaultLimits()) }

// CheckoutInput is what the launcher writes to the standard input of the
// operation checkout, as one JSON document. The descriptor 3 is the pack and
// the descriptor 4 is the empty spool file.
type CheckoutInput struct {
	Commit     string         `json:"commit"`
	Format     string         `json:"format"`
	PackSHA256 string         `json:"packSha256"`
	PackSize   int64          `json:"packSize"`
	Limits     CheckoutLimits `json:"limits"`
	// Millis is the time that is left, in milliseconds.
	Millis int64 `json:"millis"`
	// Directory is the path of the empty directory.
	Directory string `json:"directory"`
	// Code is the directory of the code location in the commit. Empty is the top.
	Code string `json:"code"`
	// Outputs are the paths below Code at which the steps of a plan phase write their
	// outputs. The commit must have no entry there.
	Outputs []string `json:"outputs,omitempty"`
}

// EncodeCheckout returns the document that the operation checkout reads.
func EncodeCheckout(in *CheckoutInput) ([]byte, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("encode the input of the checkout: %w", err)
	}

	return raw, nil
}

// CheckoutAnswer is what the operation checkout writes to its standard output,
// as one JSON document.
type CheckoutAnswer struct {
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
	// Notes are lines for the log of the job about content that the source does not have.
	Notes []string `json:"notes,omitempty"`
}

// RunLimit returns the time after which the program of the child ends itself
// for the argument list args.
func RunLimit(args []string) time.Duration {
	if len(args) != 0 && (args[0] == opCheckout || args[0] == opFiles) {
		return MaxCheckout + MaxRun
	}

	return MaxRun
}

// OneReason returns text as one line of at most MaxCheckoutReason bytes. Each
// character that does not print becomes a question mark: the text can hold names from a
// repository, and the server refuses a reason with a control, format or separator
// character.
func OneReason(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}

		return '?'
	}, strings.ToValidUTF8(text, "?"))
	if len(text) <= MaxCheckoutReason {
		return text
	}

	end := MaxCheckoutReason
	for !utf8.RuneStart(text[end]) {
		end--
	}

	return text[:end]
}

// CheckoutResult returns the answer for the notes and the error of WriteCheckout.
func CheckoutResult(notes []string, err error) CheckoutAnswer {
	switch {
	case err == nil:
		return CheckoutAnswer{Result: CheckoutOK, Reason: "", Notes: notes}
	case refusedFiles(err, false), errors.Is(err, checkout.ErrCorrupt):
		return CheckoutAnswer{Result: CheckoutCorrupt, Reason: OneReason(err.Error()), Notes: nil}
	case refusedFiles(err, true), errors.Is(err, checkout.ErrTooLarge):
		return CheckoutAnswer{Result: CheckoutTooLarge, Reason: OneReason(err.Error()), Notes: nil}
	case errors.Is(err, checkout.ErrNotEmpty):
		return CheckoutAnswer{Result: CheckoutNotEmpty, Reason: OneReason(err.Error()), Notes: nil}
	default:
		return CheckoutAnswer{Result: CheckoutFailed, Reason: OneReason(err.Error()), Notes: nil}
	}
}

// refusedFiles reports whether err is the refusal of a file set, for a limit or for its
// content.
func refusedFiles(err error, tooLarge bool) bool {
	refusal, ok := errors.AsType[*FileSetError](err)

	return ok && refusal.TooLarge == tooLarge
}

// parseCheckout checks the arguments of a checkout: it has none.
func parseCheckout(args []string) (op, error) {
	if len(args) != 1 {
		return op{}, fmt.Errorf("%w: checkout takes no argument", ErrArgs)
	}

	return newOp(opCheckout, "", ""), nil
}

// doCheckout writes the files of a commit from the pack of descriptor 3 to an
// empty directory of the step user.
func doCheckout(in *IO) error {
	input, err := readCheckoutInput(in.Stdin)
	if err != nil {
		return err
	}

	in.Sys.Umask(stepUmask)

	pack, spool := in.Sys.File(fdPack, "pack"), in.Sys.File(fdSpool, "spool")
	if pack == nil || spool == nil {
		return fmt.Errorf("%w: a descriptor is missing", ErrCheckout)
	}

	notes, err := timedCheckout(&input, pack, spool)

	return answerCheckout(in.Stdout, notes, errors.Join(err, pack.Close(), spool.Close()))
}

// answerCheckout writes the answer for the notes and err to w, and returns err.
func answerCheckout(w io.Writer, notes []string, err error) error {
	raw, encodeErr := json.Marshal(CheckoutResult(notes, err))
	if encodeErr == nil {
		_, encodeErr = w.Write(raw)
	}

	if encodeErr != nil {
		encodeErr = fmt.Errorf("write the answer: %w", encodeErr)
	}

	return errors.Join(err, encodeErr)
}

// readCheckoutInput reads the input strictly: one document, with no unknown
// field, a clean absolute directory, a time in its limit and limits that are
// not above the default ones.
func readCheckoutInput(r io.Reader) (CheckoutInput, error) {
	var none, input CheckoutInput

	if err := readInput(r, &input); err != nil {
		return none, err
	}

	if err := checkInputPlace(input.Millis, input.Directory); err != nil {
		return none, err
	}

	if err := checkCodePaths(&input); err != nil {
		return none, err
	}

	if !withinDefault(input.Limits) {
		return none, fmt.Errorf("%w: a limit is not from 1 to its default", ErrCheckout)
	}

	return input, nil
}

// readInput reads exactly one JSON document of at most maxCheckoutInput bytes from r into
// out, with no unknown field.
func readInput(r io.Reader, out any) error {
	raw, err := io.ReadAll(io.LimitReader(r, maxCheckoutInput+1))
	if err != nil {
		return fmt.Errorf("read the input: %w", err)
	}

	if len(raw) > maxCheckoutInput {
		return fmt.Errorf("%w: it has more than %d bytes", ErrCheckout, maxCheckoutInput)
	}

	if err = decodeOne(raw, out); err != nil {
		return fmt.Errorf("%w: %w", ErrCheckout, err)
	}

	return nil
}

// checkInputPlace checks the time limit and the directory of an input.
func checkInputPlace(millis int64, dir string) error {
	if millis <= 0 || millis > MaxCheckout.Milliseconds() {
		return fmt.Errorf("%w: the time is not from 1 to %d milliseconds", ErrCheckout, MaxCheckout.Milliseconds())
	}

	if !cleanAbs(dir) {
		return fmt.Errorf("%w: the directory is not a clean absolute path", ErrCheckout)
	}

	return nil
}

// checkCodePaths checks the paths of input that are in the commit.
//
// Defense in depth: the server and the launcher check these paths too; this check stays so
// that no path of a wrong caller leaves the checkout.
func checkCodePaths(input *CheckoutInput) error {
	if input.Code != "" && !filepath.IsLocal(input.Code) {
		return fmt.Errorf("%w: the directory of the code location is not a local path", ErrCheckout)
	}

	return checkOutputPaths(input.Outputs)
}

// checkOutputPaths checks the paths of the outputs of a plan phase.
func checkOutputPaths(outputs []string) error {
	for _, path := range outputs {
		if !filepath.IsLocal(path) || filepath.Clean(path) != path {
			return fmt.Errorf("%w: the path of an output is not a clean local path", ErrCheckout)
		}
	}

	return nil
}

// withinDefault reports whether each limit of l is above 0 and at most the
// default.
//
// Defense in depth: the launcher sends the default limits; this check stays so
// that a wrong caller cannot start a checkout with no limit.
func withinDefault(l CheckoutLimits) bool {
	top := DefaultCheckoutLimits()

	return l.Pack > 0 && l.Pack <= top.Pack &&
		l.Bytes > 0 && l.Bytes <= top.Bytes &&
		l.Entries > 0 && l.Entries <= top.Entries &&
		l.Objects > 0 && l.Objects <= top.Objects &&
		l.Delta > 0 && l.Delta <= top.Delta &&
		l.Tree > 0 && l.Tree <= top.Tree
}

// decodeOne reads exactly one JSON document from raw into out.
func decodeOne(raw []byte, out any) error {
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()

	if err := d.Decode(out); err != nil {
		return fmt.Errorf("decode the document: %w", err)
	}

	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errMoreThanOne
	}

	return nil
}

// errMoreThanOne reports text after the document.
var errMoreThanOne = errors.New("text follows the document")

// ReadCheckoutAnswer reads the standard output of the operation checkout
// strictly: one document of at most MaxCheckoutAnswer bytes with a known
// result. The reason comes back as one line of at most MaxCheckoutReason
// bytes.
//
// Defense in depth: the child makes such an answer; this check stays so that a
// child that runs hostile content cannot give the launcher another one.
func ReadCheckoutAnswer(raw []byte) (CheckoutAnswer, error) {
	var none, a CheckoutAnswer

	if len(raw) > MaxCheckoutAnswer {
		return none, fmt.Errorf("%w: the answer has more than %d bytes", ErrCheckout, MaxCheckoutAnswer)
	}

	if err := decodeOne(raw, &a); err != nil {
		return none, fmt.Errorf("%w: the answer: %w", ErrCheckout, err)
	}

	switch a.Result {
	case CheckoutOK, CheckoutCorrupt, CheckoutTooLarge, CheckoutNotEmpty, CheckoutFailed:
		a.Reason = OneReason(a.Reason)
		a.Notes = a.Notes[:min(len(a.Notes), checkout.MaxNotes)]

		for i := range a.Notes {
			a.Notes[i] = OneReason(a.Notes[i])
		}

		return a, nil
	default:
		return none, fmt.Errorf("%w: the answer has an unknown result", ErrCheckout)
	}
}

// timedCheckout writes the files of the commit within the time of the input.
func timedCheckout(input *CheckoutInput, pack, spool *os.File) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(input.Millis)*time.Millisecond)
	defer cancel()

	return WriteCheckout(ctx, input, pack, spool)
}

// WriteCheckout writes the files of the commit of input to its directory. The
// launcher calls it in its own process when the steps have no user of their
// own. Only ctx limits its time. The lines are for the log of the job, and most jobs have none.
func WriteCheckout(ctx context.Context, input *CheckoutInput, pack, spool *os.File) ([]string, error) {
	// Defense in depth: the launcher makes the directory and refuses a link there; this check
	// stays so that the code never goes to the target of a link or to another user.
	root, err := OpenCheckout(input.Directory, os.Geteuid())
	if err != nil {
		return nil, err
	}

	notes, err := checkout.Write(ctx, checkout.Input{
		Source: checkout.Source{
			Commit: input.Commit, Format: gitpack.Format(input.Format), PackSHA256: input.PackSHA256,
			PackSize: input.PackSize,
		},
		Pack: pack, Spool: spool,
	}, root, checkout.Limits(input.Limits))
	if err == nil {
		err = findCode(root, cmp.Or(input.Code, "."))
	}

	for i := 0; err == nil && i < len(input.Outputs); i++ {
		err = outputFree(root, input.Code, input.Outputs[i])
	}

	return notes, closeRoot(root, err)
}

// findCode returns ErrNoCode when the checkout in root has no directory dir with an
// entry. Git keeps no empty directory, so an empty one is a submodule, whose files are
// in another repository, or the top of a commit with no files.
func findCode(root *os.Root, dir string) error {
	f, err := root.Open(dir)
	if err != nil {
		return noCode(dir, err)
	}

	_, err = f.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		err = errEmptyCode
	}

	if err = cmp.Or(err, f.Close()); err != nil {
		return noCode(dir, err)
	}

	return nil
}

// outputFree returns ErrOutputTaken when the commit has an entry at path below the
// directory code of the checkout in root. A directory above the output is allowed. A link
// or a file there is refused: the commit would choose with it which file becomes the plan,
// also when the link leads to a place that does not exist yet.
func outputFree(root *os.Root, code, path string) error {
	at := code

	for part := range strings.SplitSeq(path, "/") {
		at = filepath.Join(at, part)

		info, err := root.Lstat(at)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("look for an entry at %q: %w", at, pathCause(err))
		}

		if !info.IsDir() {
			return fmt.Errorf("%w: delete or rename %q in the repository", ErrOutputTaken, at)
		}
	}

	return fmt.Errorf("%w: delete or rename %q in the repository", ErrOutputTaken, at)
}

// noCode returns ErrNoCode with the directory of the code location and the cause. The
// reason goes to the page of the job, so it has no path of the launcher and no name of a
// system call.
func noCode(dir string, cause error) error {
	return fmt.Errorf("%w: %q: %w", ErrNoCode, dir, pathCause(cause))
}

// pathCause returns the cause of a path error, with no path and no system call.
func pathCause(err error) error {
	if at, ok := errors.AsType[*fs.PathError](err); ok {
		return at.Err
	}

	return err
}
