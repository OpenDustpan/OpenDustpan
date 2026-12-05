// Command release builds and checks the release archives of one version.
//
//	release build <version> <outdir>    (make release-build VERSION=vX.Y.Z)
//	release verify <version> <dir>      (make release-verify VERSION=vX.Y.Z)
//
// build runs in the root of the work tree. The logic is in internal/release.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"opendustpan.org/opendustpan/internal/release"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := release.Run(ctx, os.Args[1:], os.Stdout, os.Stderr)

	stop()
	os.Exit(code)
}
