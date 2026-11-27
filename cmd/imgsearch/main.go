// Command imgsearch is the single binary of the image-search service: API server, indexing worker and
// operator tools are subcommands (see `imgsearch --help`).
package main

import (
	"os"

	"github.com/perryprojects/qdrant-prototype/internal/cli"
)

// version is set at build time: -ldflags "-X main.version=v1.2.3".
var version = "dev"

func main() {
	os.Exit(cli.Execute(version))
}
