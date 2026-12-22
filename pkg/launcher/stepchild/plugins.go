package stepchild

import (
	"fmt"
	"os"
	"path/filepath"
)

// The directories of the Pulumi plugins in the home of the steps.
const (
	pulumiDir   = ".pulumi"
	pulumiCache = ".pulumi/plugins"
	// pluginsLink is the name in the Pulumi home directory under which the
	// Pulumi CLI looks for its plugins.
	pluginsLink = "plugins"
)

func parsePluginCache(args []string) (op, error) {
	if len(args) != 3 || !cleanAbs(args[1]) || !stepDirIndex(filepath.Base(args[1])) ||
		!cleanAbs(args[2]) || filepath.Base(args[2]) != nameHome {
		return op{}, fmt.Errorf("%w: plugins takes a step directory and the clean absolute home directory of the steps",
			ErrArgs)
	}

	return newOp(opCache, args[1], args[2]), nil
}

func doPluginCache(o *op, in *IO) error {
	in.Sys.Umask(stepUmask)

	return LinkPluginCache(o.dir, o.name)
}

// LinkPluginCache makes the directory .pulumi/plugins in home, and links it as
// plugins in the Pulumi home directory of the step directory sDir. Run it as
// the user of the steps.
//
// The Pulumi home directory is on the memory volume and is gone after the step.
// Without the link, each step would download each plugin again, into memory.
// It refuses a directory in home that is a link.
func LinkPluginCache(sDir, home string) error {
	root, err := openOwned(home, os.Geteuid())
	if err != nil {
		return err
	}

	err = ensureDir(root, pulumiDir)
	if err == nil {
		err = ensureDir(root, pulumiCache)
	}

	err = closeRoot(root, err)
	if err != nil {
		return err
	}

	step, err := openOwned(sDir, os.Geteuid())
	if err != nil {
		return err
	}

	err = step.Symlink(filepath.Join(home, pulumiCache), filepath.Join(namePulumiHome, pluginsLink))
	if err != nil {
		err = fmt.Errorf("link the plugin directory: %w", err)
	}

	return closeRoot(step, err)
}
