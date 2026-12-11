package cli

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/importer"
)

// errLockHeld means a daemon owns the state folder.
var errLockHeld = errors.New("the whats-bridge daemon of this instance is running; stop it first (whats-bridge stop)")

// lockInstance takes the instance flock without waiting. The daemon takes the same lock at
// boot, so holding it keeps the daemon from starting while the caller works.
func lockInstance(path string) (release func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errLockHeld
		}
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func (a *app) cmdImport(args []string) error {
	fs := a.newFlagSet("import", "import -from <old bridge state folder> [-dry-run]")
	from := fs.String("from", "", "state folder of the earlier bridge to import, holding wa.db and media/ (for example ~/.old-bridge)")
	dryRun := fs.Bool("dry-run", false, "read and convert everything, write nothing")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	if *from == "" {
		fs.Usage()
		return usageError{msg: "-from is required"}
	}
	src, err := filepath.Abs(config.ExpandHome(*from))
	if err != nil {
		return err
	}
	if info, err := os.Stat(filepath.Join(src, "wa.db")); err != nil || info.IsDir() {
		return fmt.Errorf("no wa.db in %s", src)
	}
	inst, err := resolveInstance()
	if err != nil {
		return err
	}
	if filepath.Clean(src) == filepath.Clean(inst.Home) {
		return errors.New("source and destination are the same folder")
	}
	if err := os.MkdirAll(inst.Home, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(inst.Home, 0o700)
	release, err := lockInstance(inst.LockPath)
	if err != nil {
		return err
	}
	defer release()

	dest := configForHome(inst.Home)
	ctx, cancel := signalContext()
	defer cancel()
	log := slog.New(slog.NewTextHandler(a.stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	a.say("importing %s into %s%s...", src, inst.Home, map[bool]string{true: " (dry run)", false: ""}[*dryRun])
	report, err := importer.Run(ctx, importer.Options{
		From:     src,
		DBPath:   dest.DBPath,
		MediaDir: dest.MediaDir,
		Log:      log,
		DryRun:   *dryRun,
	})
	switch {
	case errors.Is(err, importer.ErrDestinationNotEmpty):
		return fmt.Errorf("%w: %s already has data; import only into a fresh state folder", err, dest.DBPath)
	case errors.Is(err, importer.ErrSourceTooOld):
		return fmt.Errorf("%w: start the earlier bridge once to migrate it, then import again", err)
	case err != nil:
		return err
	}
	fmt.Fprintln(a.stdout, report.String())
	if !*dryRun {
		a.ok("import done; next: whats-bridge start && whats-bridge pair")
	}
	return nil
}
