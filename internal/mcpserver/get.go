package mcpserver

import (
	"context"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// GetToolName is the name of the get tool.
const GetToolName = "papercuts_get"

const getDescription = "Get full papercuts by id: the original report with its context, the current metadata " +
	"(type, severity, state, resolution, duplicate_root), the current workaround in full, the current root cause, " +
	"and the addendum history (notes, workarounds, root causes, occurrences, state changes), newest first. " +
	"Use it after papercuts_search to read a papercut in detail. " +
	"Addendums are paged: addendum_counts gives the total per kind, and when addendums_truncated is true, " +
	"call again with that one id and addendum_before set to the id of the oldest addendum returned. " +
	"recorded_versions maps each tool, plugin, or client key found under a versions context key to the latest " +
	"version seen for it, and recorded_commits maps each repo_name to the latest commit seen there, each with its seen_at; " +
	"both come from the report and every occurrence, whatever page of addendums is returned, and are {} when there are none. " +
	"Compare them with your own environment before you apply a workaround: the friction may be gone. " +
	"Ids that do not exist are listed in not_found."

// getIn is the papercuts_get input (docs/design/mvp.md § 8.3).
type getIn struct {
	IDs            []int64  `json:"ids" jsonschema:"The papercut ids to get, 1 to 20."`
	AddendumLimit  *int     `json:"addendum_limit,omitempty" jsonschema:"The most addendums to return per papercut, newest first: default 20; 0 to 200 with one id and 0 to 50 with several. 0 returns no addendums, only addendum_counts and addendums_truncated."`
	AddendumKinds  []string `json:"addendum_kinds,omitempty" jsonschema:"Return only addendums of these kinds (default: every kind). addendum_counts still counts every kind."`
	AddendumBefore *int64   `json:"addendum_before,omitempty" jsonschema:"Return only addendums older than this addendum id: the id of the oldest addendum a previous call returned. Only with one id, and it must be an addendum of that papercut."`
}

// getOut is the papercuts_get output.
type getOut struct {
	Papercuts []papercutOut `json:"papercuts"`
	// NotFound lists the requested ids that name no papercut.
	NotFound []int64 `json:"not_found,omitempty"`
}

// papercutOut is a full papercut: the report, the metadata, the projection
// values, a page of addendums, and the recorded versions and commits.
type papercutOut struct {
	ID       int64       `json:"id"`
	Report   reportOut   `json:"report"`
	Metadata metadataOut `json:"metadata"`
	// CurrentWorkaround is the full text, never cut; null when there is none.
	CurrentWorkaround *string `json:"current_workaround"`
	// CurrentRootCause is the body of the latest root_cause addendum; null
	// when there is none.
	CurrentRootCause   *string        `json:"current_root_cause"`
	OccurrenceCount    int            `json:"occurrence_count"`
	LastSeenAt         time.Time      `json:"last_seen_at"`
	Addendums          []addendumOut  `json:"addendums"`
	AddendumCounts     addendumCounts `json:"addendum_counts"`
	AddendumsTruncated bool           `json:"addendums_truncated"`
	// RecordedVersions and RecordedCommits are never null: {} when the
	// record holds none (docs/design/mvp.md § 4.3).
	RecordedVersions map[string]recordedVersionOut `json:"recorded_versions"`
	RecordedCommits  map[string]recordedCommitOut  `json:"recorded_commits"`
}

// recordedVersionOut is one recorded version: the latest version a report
// or occurrence context gave for a versions key, and that context's
// created_at.
type recordedVersionOut struct {
	Version string    `json:"version"`
	SeenAt  time.Time `json:"seen_at"`
}

// recordedCommitOut is one recorded commit: the latest commit a report or
// occurrence context gave for a repo_name, and that context's created_at.
type recordedCommitOut struct {
	Commit string    `json:"commit"`
	SeenAt time.Time `json:"seen_at"`
}

// reportOut is the original, insert-only report (docs/design/mvp.md § 4.1).
type reportOut struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	// Workaround is the workaround given with the report, if any.
	Workaround *string        `json:"workaround,omitempty"`
	Context    map[string]any `json:"context"`
	CreatedAt  time.Time      `json:"created_at"`
}

// metadataOut is the editable metadata (docs/design/mvp.md § 4.5).
type metadataOut struct {
	Type           papercuts.Type        `json:"type"`
	Severity       papercuts.Severity    `json:"severity"`
	Active         bool                  `json:"active"`
	Resolution     *papercuts.Resolution `json:"resolution,omitempty"`
	ResolutionNote *string               `json:"resolution_note,omitempty"`
	DuplicateOf    *int64                `json:"duplicate_of,omitempty"`
	// DuplicateRoot is the end of the duplicate_of chain, present only on a
	// duplicate.
	DuplicateRoot *int64         `json:"duplicate_root,omitempty"`
	ResolvedAt    *time.Time     `json:"resolved_at,omitempty"`
	Context       map[string]any `json:"context"`
	UpdatedAt     time.Time      `json:"updated_at"`
}

// addendumOut is one addendum (docs/design/mvp.md § 4.2).
type addendumOut struct {
	ID   int64                  `json:"id"`
	Kind papercuts.AddendumKind `json:"kind"`
	// Body is absent on a state_change and may be absent on an occurrence.
	Body      *string        `json:"body,omitempty"`
	Context   map[string]any `json:"context"`
	CreatedAt time.Time      `json:"created_at"`
}

// addendumCounts is a papercut's total number of addendums per kind.
type addendumCounts struct {
	Note        int `json:"note"`
	Workaround  int `json:"workaround"`
	Occurrence  int `json:"occurrence"`
	StateChange int `json:"state_change"`
	RootCause   int `json:"root_cause"`
}

var getInputSchema = inputSchema[getIn](func(p map[string]*jsonschema.Schema) {
	p["addendum_kinds"].Items.Enum = enum(papercuts.AddendumKinds)
})

func addGetTool(s *mcp.Server, opts Options) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        GetToolName,
		Description: getDescription,
		InputSchema: getInputSchema,
		Annotations: readOnly("Get papercuts"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getIn) (*mcp.CallToolResult, getOut, error) {
		res, err := opts.Getter.Get(ctx, papercuts.GetInput{
			IDs: in.IDs, AddendumLimit: in.AddendumLimit, AddendumKinds: in.AddendumKinds, AddendumBefore: in.AddendumBefore,
		})
		if err != nil {
			return toolError[getOut](ctx, opts.Logger, GetToolName, err)
		}
		out := getOut{Papercuts: make([]papercutOut, len(res.Records)), NotFound: res.NotFound}
		for i, r := range res.Records {
			out.Papercuts[i] = newPapercut(r)
		}
		return result(out)
	})
}

// newPapercut encodes a record as a full papercut.
func newPapercut(r papercuts.Record) papercutOut {
	pc, pr := r.Papercut, r.Projection
	out := papercutOut{
		ID: pc.ID,
		Report: reportOut{
			Title: pc.Title, Description: pc.Description, Workaround: pc.Workaround,
			Context: orEmpty(pc.Context), CreatedAt: pc.CreatedAt,
		},
		Metadata:           newMetadata(r.Metadata, r.DuplicateRoot),
		CurrentWorkaround:  pr.CurrentWorkaround,
		CurrentRootCause:   pr.CurrentRootCause,
		OccurrenceCount:    pr.OccurrenceCount,
		LastSeenAt:         pr.LastSeenAt,
		Addendums:          make([]addendumOut, len(r.Addendums)),
		AddendumsTruncated: r.AddendumsTruncated,
		AddendumCounts: addendumCounts{
			Note:        r.AddendumCounts[papercuts.AddendumNote],
			Workaround:  r.AddendumCounts[papercuts.AddendumWorkaround],
			Occurrence:  r.AddendumCounts[papercuts.AddendumOccurrence],
			StateChange: r.AddendumCounts[papercuts.AddendumStateChange],
			RootCause:   r.AddendumCounts[papercuts.AddendumRootCause],
		},
	}
	for i, a := range r.Addendums {
		out.Addendums[i] = newAddendum(a)
	}
	out.RecordedVersions = make(map[string]recordedVersionOut, len(r.RecordedVersions))
	for k, v := range r.RecordedVersions {
		out.RecordedVersions[k] = recordedVersionOut{Version: v.Version, SeenAt: v.SeenAt}
	}
	out.RecordedCommits = make(map[string]recordedCommitOut, len(r.RecordedCommits))
	for k, c := range r.RecordedCommits {
		out.RecordedCommits[k] = recordedCommitOut{Commit: c.Commit, SeenAt: c.SeenAt}
	}
	return out
}

// newMetadata encodes metadata, with root as its duplicate_root.
func newMetadata(md papercuts.Metadata, root *int64) metadataOut {
	return metadataOut{
		Type: md.Type, Severity: md.Severity, Active: md.Active, Resolution: md.Resolution, ResolutionNote: md.ResolutionNote,
		DuplicateOf: md.DuplicateOf, DuplicateRoot: root, ResolvedAt: md.ResolvedAt,
		Context: orEmpty(md.Context), UpdatedAt: md.UpdatedAt,
	}
}

// newAddendum encodes an addendum.
func newAddendum(a papercuts.Addendum) addendumOut {
	return addendumOut{ID: a.ID, Kind: a.Kind, Body: a.Body, Context: orEmpty(a.Context), CreatedAt: a.CreatedAt}
}

// orEmpty returns m, or an empty object for nil, so a context is always a
// JSON object on the wire.
func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
