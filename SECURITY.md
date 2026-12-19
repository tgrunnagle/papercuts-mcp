# Security policy

## Reporting a vulnerability

Please report vulnerabilities privately, through GitHub's
[private vulnerability reporting](https://github.com/tgrunnagle/papercuts-mcp/security/advisories/new).
Do not open a public issue, pull request, or discussion for one.

Include what you can of:

- the affected version (`papercuts-mcp version`) or commit,
- the configuration involved, in particular whether authentication (`PAPERCUTS_AUTH_ENABLED`) is on,
- steps to reproduce, and the impact you expect.

This is a project maintained in spare time, so there is no guaranteed response time, but reports are
acknowledged as soon as practical and fixed before they are disclosed.

## Supported versions

Security fixes land on `main` and ship in the next release. Published releases are not patched, so
upgrade to the latest one, from the
[releases page](https://github.com/tgrunnagle/papercuts-mcp/releases), to get a fix. The README's
Releases section says how to verify that a download or image was built and signed by this
repository's release workflow.

## Scope

The README states the server's security model. Some behavior it describes is by design and is not a
vulnerability:

- With authentication off (the default), anyone who can reach the port can read and write every
  papercut. The compose stack publishes the port on `127.0.0.1` only for that reason.
- The server speaks plain HTTP. Publishing it beyond loopback needs a TLS-terminating proxy.
- Secret redaction on write (`PAPERCUTS_REDACT`) is a best-effort safety net. A secret it misses is
  not a vulnerability unless the pattern is one it claims to catch.

Reports in scope include, for example, a way to bypass token validation when authentication is on, a
way to read or write data from beyond the published address, and secrets leaking into logs or error
messages.
