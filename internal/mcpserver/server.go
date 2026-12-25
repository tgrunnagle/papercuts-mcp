package mcpserver

import (
	"context"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// Name is the server name every handshake reports.
const Name = "papercuts-mcp"

// Instructions is the server instructions text of docs/design/mvp.md § 8.2.
// Clients on protocol 2026-07-28 receive it through server/discover and
// legacy clients through initialize. It is wire-visible: change it only
// together with § 8.2, which TestInstructionsMatchDesign holds it to.
const Instructions = "Known gotchas, workarounds, known issues, and flaky tools for this workflow (\"papercuts\"). " +
	"Before non-trivial work, call `papercuts_search` with your context (e.g. `repo_name`) to learn known workarounds. " +
	"When you hit friction that cost you time, or find a bug outside your task, search first, then either `papercuts_record_occurrence` or `papercuts_report` (with type `bug` for a bug), and continue your task. " +
	"Never include secrets, and never report security vulnerabilities: reports are permanent, and redaction does not catch such details. " +
	"For detailed guidance use the `papercuts-*` skills or prompts."

// Searcher runs papercuts_search (papercuts.Searcher implements it).
type Searcher interface {
	Search(ctx context.Context, in papercuts.SearchInput) (papercuts.SearchOutput, error)
}

// Getter runs papercuts_get (papercuts.Service implements it).
type Getter interface {
	Get(ctx context.Context, in papercuts.GetInput) (papercuts.GetResult, error)
}

// Writer runs the write tools: papercuts_report, papercuts_record_occurrence,
// papercuts_add_addendum, and papercuts_update (papercuts.Service
// implements it).
type Writer interface {
	Report(ctx context.Context, r papercuts.Report, confirmNew bool) (papercuts.ReportResult, error)
	RecordOccurrence(ctx context.Context, in papercuts.OccurrenceInput) (papercuts.OccurrenceResult, error)
	AddAddendum(ctx context.Context, in papercuts.AddendumInput) (papercuts.AddendumResult, error)
	Update(ctx context.Context, req papercuts.UpdateRequest) (papercuts.UpdateResult, error)
}

// Options holds what the tool handlers call. A tool whose dependency is nil
// is still listed, so tools/list is the same in every build, but calling it
// panics; only tests that never call it leave it nil.
type Options struct {
	Searcher Searcher
	Getter   Getter
	Writer   Writer
	// Logger receives the errors a tool hides from the client behind a
	// generic message; nil discards them.
	Logger *slog.Logger
}

// New returns the papercuts MCP server, reporting version as its build
// version, with every tool, skill prompt, and resource registered. It
// advertises the tools, prompts, and resources capabilities, without
// list-changed notifications because a stateless server cannot send them,
// and without resource subscriptions. It declares no extension: the Skills
// extension is not served in v1 (docs/design/mvp.md § 8.4, Outcome C).
func New(version string, opts Options) *mcp.Server {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	s := mcp.NewServer(&mcp.Implementation{Name: Name, Version: version}, &mcp.ServerOptions{
		Instructions: Instructions,
		Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{},
			Prompts:   &mcp.PromptCapabilities{},
			Resources: &mcp.ResourceCapabilities{},
		},
	})
	addSkillPrompts(s)
	addResources(s)
	addSearchTool(s, opts)
	addGetTool(s, opts)
	addReportTool(s, opts)
	addRecordOccurrenceTool(s, opts)
	addAddAddendumTool(s, opts)
	addUpdateTool(s, opts)
	return s
}

// readOnly are the annotations of the read tools (docs/design/mvp.md § 8.3):
// they change nothing, a repeat returns the same answer, and they touch only
// the server's own database.
func readOnly(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: new(false)}
}
