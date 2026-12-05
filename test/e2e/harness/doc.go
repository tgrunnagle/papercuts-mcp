// Package harness is the shared client the e2e tiers drive a deployed
// instance with (docs/design/mvp.md § 11). Its client is compiled only with
// the e2e or e2e_vector build tag; the pure helpers below it have none, so
// task test checks them without a deployment.
//
//   - Tier names a tier's task target. A test gets the instance URL, or an MCP
//     session, through its tier, and fails naming that target when
//     PAPERCUTS_E2E_URL is unset.
//   - Client calls a tool and fails the test with the tool's message on an
//     unexpected isError.
//   - RunTag is unique to one run of a test binary. RepoName (RepoNameFor
//     outside a test) puts it into every repo_name a test writes, so a
//     test's assertions see only that run's papercuts, even on a kept
//     instance that earlier runs wrote to.
//   - Every papercut a Client creates is resolved as invalid when its test
//     ends, so the duplicate check of a later run, which spans every repo but
//     never checks invalid papercuts, does not meet it again.
//   - Client.RenderedCalls gets a prompt and returns its rendered calls: the
//     fenced json blocks of its argument preamble (JSONBlocks), each a
//     ready-to-send tool argument object, so a scenario runs the exact calls
//     a skill hands an agent.
//   - SharedTitleWords and TitleSimilarity (pg_trgm's similarity) let a test
//     check that a report it expects to be created stays clear of the
//     duplicate check's title rules (docs/design/mvp.md § 7.4).
package harness
