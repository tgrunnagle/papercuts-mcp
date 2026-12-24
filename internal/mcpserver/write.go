package mcpserver

import (
	"context"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
)

// The names of the write tools.
const (
	ReportToolName           = "papercuts_report"
	RecordOccurrenceToolName = "papercuts_record_occurrence"
	AddAddendumToolName      = "papercuts_add_addendum"
)

// appendOnly are the annotations of the tools that only append
// (docs/design/mvp.md § 8.3): they write, a repeat appends again, they
// destroy nothing, and they touch only the server's own database. A reopen
// changes state, but everything it clears is kept in its state_change
// addendum.
func appendOnly(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, DestructiveHint: new(false), OpenWorldHint: new(false)}
}

const reportDescription = "Report a new papercut: friction that cost you time, such as a gotcha, a flaky tool, " +
	"or a known issue with its workaround, or a bug you found outside your task. Search first with papercuts_search. " +
	"Set type to bug when software does not do what it is meant to do, whoever ships it; leave it as friction, the default, " +
	"for any other problem in the workflow around the work, such as a misleading doc, a setup trap, or a flaky test. " +
	"Never report a security vulnerability: reports are permanent and redaction does not catch such details, " +
	"so use the project's private channel for it. " +
	"The server checks the report against existing papercuts before creating it: when it likely duplicates " +
	"an active papercut, or is a regression of one recently fixed, nothing is created and the result is " +
	"status possible_duplicates with up to 5 candidates (each with match_kind duplicate or regression) and " +
	"next_steps saying what to do for each. Otherwise the result is status created with the new papercut's summary. " +
	"Pass your context (e.g. {\"repo_name\": \"org/repo\", \"tool\": \"docker\"}). Never include secrets; " +
	"any that slip through are replaced with [REDACTED:<kind>] markers and listed in redacted."

// reportIn is the papercuts_report input (docs/design/mvp.md § 8.3).
type reportIn struct {
	Title       string         `json:"title" jsonschema:"A short, specific summary of the problem, 1 to 200 characters on one line."`
	Description string         `json:"description" jsonschema:"What happened, what you expected, and how you hit it, up to 8000 characters."`
	Workaround  *string        `json:"workaround,omitempty" jsonschema:"What got you past it, if anything, up to 8000 characters."`
	Type        *string        `json:"type,omitempty" jsonschema:"What the papercut records: friction (the default: a problem in the workflow around the work) or bug (software that does not do what it is meant to do)."`
	Severity    *string        `json:"severity,omitempty" jsonschema:"How much it costs: low, medium (the default), or high. For friction, the time it takes; for a bug, the consequence for whoever hits it."`
	Context     map[string]any `json:"context,omitempty" jsonschema:"A JSON object describing where it happened, e.g. {\"repo_name\": \"org/repo\", \"tool\": \"docker\"}. Keys use letters, digits, _ and - (no dots)."`
	ConfirmNew  bool           `json:"confirm_new,omitempty" jsonschema:"Create the papercut even though it matched existing ones: pass true only after a possible_duplicates result whose candidates are not the same problem."`
}

// reportWriteOut is the papercuts_report output.
type reportWriteOut struct {
	Status papercuts.ReportStatus `json:"status"`
	// Papercut is the new papercut's summary when status is created.
	Papercut *summary `json:"papercut,omitempty"`
	// Candidates and NextSteps are present when status is
	// possible_duplicates.
	Candidates []candidate   `json:"candidates,omitempty"`
	NextSteps  *nextSteps    `json:"next_steps,omitempty"`
	Redacted   []redact.Kind `json:"redacted,omitempty"`
}

// candidate is a papercut a blocked report likely duplicates: its summary,
// with current_workaround cut like any summary, and the pool it matched in.
type candidate struct {
	summary
	MatchKind papercuts.MatchKind `json:"match_kind"`
}

// nextSteps tells the agent what to do with a possible_duplicates result,
// one string per situation (docs/design/mvp.md § 7.4).
type nextSteps struct {
	Duplicate  string `json:"duplicate"`
	Regression string `json:"regression"`
	NoMatch    string `json:"no_match"`
}

// possibleDuplicatesNextSteps is the next_steps of every possible_duplicates
// result.
var possibleDuplicatesNextSteps = nextSteps{
	Duplicate: "If a candidate with match_kind duplicate is the same problem, call papercuts_record_occurrence " +
		"with its id (and what you saw in body) instead of reporting; if you learned something new, also call " +
		"papercuts_add_addendum on it with kind workaround (a better way past it) or kind note.",
	Regression: "If a candidate with match_kind regression is the same problem, its fix did not hold: call " +
		"papercuts_record_occurrence with its id, reopen: true, and what you saw in body. That reactivates it " +
		"and records the occurrence.",
	NoMatch: "If no candidate is the same problem, call papercuts_report again with the same arguments " +
		"and confirm_new: true.",
}

var (
	reportInputSchema = inputSchema[reportIn](func(p map[string]*jsonschema.Schema) {
		p["type"].Enum = enum(papercuts.Types)
		p["severity"].Enum = enum(papercuts.Severities)
	})
	reportWriteOutputSchema = writeOutputSchema[reportWriteOut]()
)

func addReportTool(s *mcp.Server, opts Options) {
	mcp.AddTool(s, &mcp.Tool{
		Name:         ReportToolName,
		Description:  reportDescription,
		InputSchema:  reportInputSchema,
		OutputSchema: reportWriteOutputSchema,
		Annotations:  appendOnly("Report a papercut"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in reportIn) (*mcp.CallToolResult, reportWriteOut, error) {
		r := papercuts.Report{Title: in.Title, Description: in.Description, Workaround: in.Workaround, Context: in.Context}
		if in.Type != nil {
			r.Type = papercuts.Type(*in.Type)
		}
		if in.Severity != nil {
			r.Severity = papercuts.Severity(*in.Severity)
		}
		res, err := opts.Writer.Report(ctx, r, in.ConfirmNew)
		if err != nil {
			return toolError[reportWriteOut](ctx, opts.Logger, ReportToolName, err)
		}
		out := reportWriteOut{Status: res.Status, Redacted: res.Redacted}
		if res.Status == papercuts.ReportCreated {
			out.Papercut = new(newSummary(res.Summary))
		} else {
			out.Candidates = make([]candidate, len(res.Candidates))
			for i, c := range res.Candidates {
				out.Candidates[i] = candidate{summary: newSummary(c.Summary), MatchKind: c.MatchKind}
			}
			out.NextSteps = &possibleDuplicatesNextSteps
		}
		return result(out)
	})
}

const recordOccurrenceDescription = "Record that you hit a known papercut again: it raises its occurrence count " +
	"and last seen time, which rank it higher. Use it instead of papercuts_report when a search or a " +
	"possible_duplicates result shows the same problem. " +
	"A papercut that was resolved needs reopen: true, which records a regression: it reactivates the papercut " +
	"and keeps the old resolution in a state_change addendum. Returns the papercut's updated summary."

// occurrenceIn is the papercuts_record_occurrence input.
type occurrenceIn struct {
	ID      int64          `json:"id" jsonschema:"The papercut you hit again."`
	Body    *string        `json:"body,omitempty" jsonschema:"What you saw this time, if it adds anything, up to 8000 characters."`
	Context map[string]any `json:"context,omitempty" jsonschema:"A JSON object describing where it happened this time, e.g. {\"repo_name\": \"org/repo\"}."`
	Reopen  bool           `json:"reopen,omitempty" jsonschema:"Required when the papercut is resolved: true records a regression and reactivates it. On an active papercut it changes nothing."`
}

// occurrenceWriteOut is the papercuts_record_occurrence output: the updated summary.
type occurrenceWriteOut struct {
	Papercut summary       `json:"papercut"`
	Redacted []redact.Kind `json:"redacted,omitempty"`
}

var (
	occurrenceInputSchema       = inputSchema[occurrenceIn](nil)
	occurrenceWriteOutputSchema = writeOutputSchema[occurrenceWriteOut]()
)

func addRecordOccurrenceTool(s *mcp.Server, opts Options) {
	mcp.AddTool(s, &mcp.Tool{
		Name:         RecordOccurrenceToolName,
		Description:  recordOccurrenceDescription,
		InputSchema:  occurrenceInputSchema,
		OutputSchema: occurrenceWriteOutputSchema,
		Annotations:  appendOnly("Record a papercut occurrence"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in occurrenceIn) (*mcp.CallToolResult, occurrenceWriteOut, error) {
		res, err := opts.Writer.RecordOccurrence(ctx, papercuts.OccurrenceInput{
			ID: in.ID, Body: in.Body, Context: in.Context, Reopen: in.Reopen,
		})
		if err != nil {
			return toolError[occurrenceWriteOut](ctx, opts.Logger, RecordOccurrenceToolName, err)
		}
		return result(occurrenceWriteOut{Papercut: newSummary(res.Summary), Redacted: res.Redacted})
	})
}

const addAddendumDescription = "Add a note, a workaround, or a root cause to a papercut. " +
	"kind workaround records a better way past it and becomes the papercut's current_workaround; " +
	"it needs an active papercut (reactivate a resolved one first with papercuts_update, active: true). " +
	"kind root_cause briefly states what actually causes it (1 to 300 characters; keep it to one line), once you know, " +
	"especially when the title names only one symptom; the latest one is shown as root_cause in every summary " +
	"and searched like the title, and older ones stay in the history. It is accepted on any papercut. " +
	"kind note adds anything else worth knowing, such as the longer explanation of a root cause, on any papercut. " +
	"To record that you hit it again, use papercuts_record_occurrence instead. " +
	"Returns the addendum and the papercut's updated summary."

// addendumIn is the papercuts_add_addendum input.
type addendumIn struct {
	ID      int64          `json:"id" jsonschema:"The papercut to add to."`
	Kind    string         `json:"kind" jsonschema:"workaround (a way past it), root_cause (a short statement of what actually causes it), or note (anything else)."`
	Body    string         `json:"body" jsonschema:"The workaround or the note, 1 to 8000 characters; the root cause, 1 to 300 characters."`
	Context map[string]any `json:"context,omitempty" jsonschema:"A JSON object describing where it applies, e.g. {\"repo_name\": \"org/repo\"}."`
}

// addendumWriteOut is the papercuts_add_addendum output.
type addendumWriteOut struct {
	Addendum addendumOut   `json:"addendum"`
	Papercut summary       `json:"papercut"`
	Redacted []redact.Kind `json:"redacted,omitempty"`
}

var (
	addendumInputSchema = inputSchema[addendumIn](func(p map[string]*jsonschema.Schema) {
		p["kind"].Enum = enum(papercuts.AgentWritableKinds)
	})
	addendumOutputSchema = writeOutputSchema[addendumWriteOut]()
)

func addAddAddendumTool(s *mcp.Server, opts Options) {
	mcp.AddTool(s, &mcp.Tool{
		Name:         AddAddendumToolName,
		Description:  addAddendumDescription,
		InputSchema:  addendumInputSchema,
		OutputSchema: addendumOutputSchema,
		Annotations:  appendOnly("Add a note, workaround, or root cause"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in addendumIn) (*mcp.CallToolResult, addendumWriteOut, error) {
		res, err := opts.Writer.AddAddendum(ctx, papercuts.AddendumInput{
			ID: in.ID, Kind: papercuts.AddendumKind(in.Kind), Body: in.Body, Context: in.Context,
		})
		if err != nil {
			return toolError[addendumWriteOut](ctx, opts.Logger, AddAddendumToolName, err)
		}
		return result(addendumWriteOut{
			Addendum: newAddendum(res.Addendum),
			Papercut: newSummary(res.Summary),
			Redacted: res.Redacted,
		})
	})
}
