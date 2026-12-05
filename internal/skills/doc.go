// Package skills embeds the built-in skill markdown and the context-keys
// reference, and renders the skills as MCP prompts (docs/design/mvp.md § 8.4).
//
// Each skill is one <name>/SKILL.md file with name and description
// frontmatter. The files hold no template actions: a skill resource serves
// the file's bytes unchanged, and a prompt is a short argument preamble,
// rendered with text/template from the prompt's arguments, followed by the
// file's body without its frontmatter.
package skills
