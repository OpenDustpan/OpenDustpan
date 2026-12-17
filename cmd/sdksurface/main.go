// Command sdksurface checks the public Go API from the module root.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"opendustpan.org/opendustpan/internal/tools/sdksurface"
)

func main() {
	update := flag.Bool("write", false, "write the API snapshot")
	flag.Parse()
	if err := sdksurface.Run(context.Background(), ".", sdksurface.Options{Write: *update}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
