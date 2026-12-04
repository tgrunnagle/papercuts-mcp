package mcpserver

import "github.com/modelcontextprotocol/go-sdk/mcp"

// Name is the server name every handshake reports.
const Name = "papercuts-mcp"

// Instructions is the server instructions text of docs/design/mvp.md § 8.2.
// Clients on protocol 2026-07-28 receive it through server/discover and
// legacy clients through initialize. It is wire-visible: change it only
// together with § 8.2, which TestInstructionsMatchDesign holds it to.
const Instructions = "Known gotchas, workarounds, known issues, and flaky tools for this workflow (\"papercuts\"). " +
	"Before non-trivial work, call `papercuts_search` with your context (e.g. `repo_name`) to learn known workarounds. " +
	"When you hit friction that cost you time, search first, then either `papercuts_record_occurrence` or `papercuts_report`, and continue your task. " +
	"Never include secrets. " +
	"For detailed guidance use the `papercuts-*` skills or prompts."

// New returns the papercuts MCP server, reporting version as its build
// version. It advertises the tools capability, without list-changed
// notifications because a stateless server cannot send them. Tools,
// prompts, and resources are registered here as later issues add them.
func New(version string) *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: Name, Version: version}, &mcp.ServerOptions{
		Instructions: Instructions,
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
}
