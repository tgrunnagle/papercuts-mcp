package mcpserver

import (
	"context"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
)

// UpdateToolName is the name of the metadata tool.
const UpdateToolName = "papercuts_update"

const updateDescription = "Edit a papercut's metadata: type (friction or bug), severity, state, resolution, and metadata context. " +
	"Pass only the fields to change; an omitted field is unchanged, and null is not accepted (except inside " +
	"context_patch). Repeating a call is a no-op. " +
	"Resolve with active: false, resolution, and resolution_note (and duplicate_of when resolution is duplicate). " +
	"Reactivate with active: true, which clears the resolution and the fix links (fix, github.pr_url) and keeps " +
	"them in a state_change addendum. " +
	"context_patch is a JSON merge patch on the metadata context: null deletes a key, objects merge, " +
	"arrays and other values replace, e.g. {\"github\": {\"pr_url\": \"https://…\"}, \"fix\": {\"kind\": \"test\"}}. " +
	"Returns the updated metadata and summary."

// updateIn is the papercuts_update input (docs/design/mvp.md § 4.5, § 8.3).
// Its fields track presence: an omitted field, an explicit null, and a
// value decode differently, which a pointer field cannot tell apart. The
// listed schema, updateInputSchema, is written by hand to declare each
// field's non-null type, so the SDK rejects a null before the handler runs;
// the service rejects one too.
type updateIn = papercuts.UpdateRequest

// updateInputSchema is the papercuts_update input schema. It mirrors
// updateIn's JSON fields, and like an inferred schema admits no other
// property.
var updateInputSchema = &jsonschema.Schema{
	Type:     "object",
	Required: []string{"id"},
	Properties: map[string]*jsonschema.Schema{
		"id": {Type: "integer", Description: "The papercut to edit."},
		"type": {Type: "string", Enum: enum(papercuts.Types),
			Description: "What the papercut records: friction (a problem in the workflow around the work) or bug (software that does not do what it is meant to do)."},
		"severity": {Type: "string", Enum: enum(papercuts.Severities),
			Description: "How much it costs: low, medium, or high. For friction, the time it takes; for a bug, the consequence for whoever hits it."},
		"active": {Type: "boolean",
			Description: "false resolves the papercut (with resolution and resolution_note); true reactivates a resolved one (alone, without resolution fields)."},
		"resolution": {Type: "string", Enum: enum(papercuts.Resolutions),
			Description: "Why it is resolved. Only with active: false, or on a papercut already resolved."},
		"resolution_note": {Type: "string",
			Description: "The reason for the resolution, e.g. what fixed it, up to 8000 characters. Only with active: false, or on a papercut already resolved."},
		"duplicate_of": {Type: "integer",
			Description: "The papercut this one duplicates: required with resolution duplicate, and only with it."},
		"context_patch": {Type: "object",
			Description: "A JSON merge patch (RFC 7396) applied to the metadata context: null deletes a key, objects merge, arrays and other values replace. Keys use letters, digits, _ and - (no dots)."},
	},
	AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
}

// updateWriteOut is the papercuts_update output.
type updateWriteOut struct {
	Metadata metadataOut   `json:"metadata"`
	Papercut summary       `json:"papercut"`
	Redacted []redact.Kind `json:"redacted,omitempty"`
}

var updateOutputSchema = writeOutputSchema[updateWriteOut]()

// destructiveIdempotent are papercuts_update's annotations
// (docs/design/mvp.md § 8.3): it overwrites type, severity, context, and
// notes with no history and can hide papercuts from default searches, so clients
// should confirm it, and a repeated call is a no-op.
func destructiveIdempotent(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)}
}

func addUpdateTool(s *mcp.Server, opts Options) {
	mcp.AddTool(s, &mcp.Tool{
		Name:         UpdateToolName,
		Description:  updateDescription,
		InputSchema:  updateInputSchema,
		OutputSchema: updateOutputSchema,
		Annotations:  destructiveIdempotent("Update papercut metadata"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in updateIn) (*mcp.CallToolResult, updateWriteOut, error) {
		res, err := opts.Writer.Update(ctx, in)
		if err != nil {
			return toolError[updateWriteOut](ctx, opts.Logger, UpdateToolName, err)
		}
		return result(updateWriteOut{
			Metadata: newMetadata(res.Metadata, res.DuplicateRoot),
			Papercut: newSummary(res.Summary),
			Redacted: res.Redacted,
		})
	})
}
