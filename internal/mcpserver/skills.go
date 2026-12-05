package mcpserver

import (
	"context"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/skills"
)

// ContextKeysURI is the URI of the context-keys reference resource
// (docs/design/mvp.md § 8.4).
const ContextKeysURI = "papercuts://reference/context-keys"

// markdown is the MIME type of every resource.
const markdown = "text/markdown"

// SkillURI returns the URI of a skill's resource, laid out as the Skills
// extension (SEP-2640) maps a skill to resources.
func SkillURI(name string) string {
	return "skill://" + name + "/SKILL.md"
}

// addSkillPrompts registers one prompt per skill (§ 8.4): its name and
// description are the skill's, and its text is the skill's argument
// preamble followed by the skill's body.
func addSkillPrompts(s *mcp.Server) {
	for _, sk := range skills.All() {
		p := &mcp.Prompt{Name: sk.Name, Description: sk.Description}
		for _, a := range sk.Arguments {
			p.Arguments = append(p.Arguments, &mcp.PromptArgument{Name: a.Name, Description: a.Description})
		}
		name, description := sk.Name, sk.Description
		s.AddPrompt(p, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			text, err := skills.Render(name, req.Params.Arguments)
			if err != nil {
				var ae *skills.ArgumentError
				if errors.As(err, &ae) {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: err.Error()}
				}
				return nil, err
			}
			return &mcp.GetPromptResult{
				Description: description,
				Messages:    []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: text}}},
			}, nil
		})
	}
}

// addResources registers the static resources (§ 8.4): one skill://
// resource per skill, serving the embedded SKILL.md unchanged, and the
// context-keys reference. Nothing from a request reaches their text, so a
// Skills extension digest over these bytes stays valid.
func addResources(s *mcp.Server) {
	for _, sk := range skills.All() {
		addStaticResource(s, &mcp.Resource{URI: SkillURI(sk.Name), Name: sk.Name, Description: sk.Description}, sk.Raw)
	}
	addStaticResource(s, &mcp.Resource{
		URI:         ContextKeysURI,
		Name:        "papercuts-context-keys",
		Title:       "Papercuts context keys",
		Description: "The well-known context keys for papercut reports, addendums, metadata, and search filters, with the context rules.",
	}, skills.ContextKeys())
}

func addStaticResource(s *mcp.Server, r *mcp.Resource, content []byte) {
	r.MIMEType = markdown
	r.Size = int64(len(content))
	text := string(content)
	uri := r.URI
	s.AddResource(r, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: markdown, Text: text}}}, nil
	})
}
