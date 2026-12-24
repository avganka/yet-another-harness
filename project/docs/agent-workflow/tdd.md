---
name: tdd
description: Test-driven development at public seams with boundary-only mocking.
---

# Test-Driven Development

Read `GLOSSARY.md` and relevant `docs/adr/` (if present) so test names and interfaces match domain vocabulary.

## Behavior at public seams

- **Test observable behavior through public interfaces (seams), never internals.** Tests must describe *what* works, survive internal refactors, and never assert on private methods, call counts/order, or side channels bypassing the public interface.
- **Test only at seams agreed in the spec.** Do not invent unconfirmed internal seams.
- **Mock at external system boundaries only** (external HTTP/APIs, clock/randomness, external services, or filesystem/DB when a real test instance isn't appropriate). Never mock your own modules or internal collaborators; pass external boundaries via dependency injection or narrow operation-specific functions rather than generic conditional fetchers. *(Optional examples on disk: `docs/agent-workflow/tests.md`, `docs/agent-workflow/mocking.md`.)*

## Anti-patterns

- **Implementation-coupled**: mocking internal collaborators or asserting internal call order.
- **Tautological**: recomputing expected values with the same formula as production code instead of asserting an independent known literal or spec example.
- **Horizontal slicing**: writing a batch of speculative tests upfront before implementing any slice.

## When to run full Red → Green vs. direct verification

- **New or changed behavior**: work in vertical slices — write one failing test at the agreed seam, verify it fails for the expected reason, write the minimal code to pass, repeat. Don't add speculative features or premature refactors during the loop.
- **Trivial changes & localized fixes** (config, wiring, renames, formatting, or narrow review fixes already covered by existing tests): skip artificial Red → Green micro-cycles; apply the minimal change directly and verify with targeted tests/typechecks.
