package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// errHelp ends a command after it printed its own help; the exit status is 0.
var errHelp = errors.New("help requested")

// flagSet is a flag.FlagSet that returns errors instead of exiting, with a synopsis line.
type flagSet struct {
	*flag.FlagSet
	synopsis string
}

func newFlagSet(name, synopsis string, out io.Writer) *flagSet {
	fs := &flagSet{FlagSet: flag.NewFlagSet(name, flag.ContinueOnError), synopsis: synopsis}
	fs.SetOutput(out)
	fs.Usage = func() {
		fmt.Fprintf(out, "Usage: whats-bridge %s\n", synopsis)
		hasFlags := false
		fs.VisitAll(func(*flag.Flag) { hasFlags = true })
		if hasFlags {
			fmt.Fprintln(out, "\nFlags:")
			fs.PrintDefaults()
		}
	}
	return fs
}

// parse parses args and refuses leftover positional arguments unless allowArgs is set.
func (fs *flagSet) parse(args []string, allowArgs bool) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return errHelp
		}
		return usageError{}
	}
	if !allowArgs && fs.NArg() > 0 {
		fs.Usage()
		return usageError{msg: fmt.Sprintf("unexpected argument: %s", strings.Join(fs.Args(), " "))}
	}
	return nil
}
