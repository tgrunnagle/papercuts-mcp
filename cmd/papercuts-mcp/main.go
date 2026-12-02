// Command papercuts-mcp is the papercuts MCP server and its maintenance commands.
package main

import (
	"fmt"
	"os"
)

// version is set at link time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Printf("papercuts-mcp %s\n", version)
		return
	}
	fmt.Fprintln(os.Stderr, "papercuts-mcp: not implemented")
	os.Exit(1)
}
