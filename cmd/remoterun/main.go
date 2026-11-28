// Command remoterun is an encrypted TCP remote-control and file-transfer
// tool for AI agents.
//
// Run `remoterun help` for usage.
package main

import (
	"os"

	"remoterun/internal/app"
)

func main() {
	os.Exit(app.Main(os.Args[1:]))
}
