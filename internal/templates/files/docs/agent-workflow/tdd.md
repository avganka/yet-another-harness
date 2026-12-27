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

## Anti-patterns & Conscious Test Filter

Before writing any test, name in **one sentence** the user-facing behavior that would break if someone rewrote the code from scratch. If you cannot — do not write the test.

Never add:
- **Existence tests:** "route exists", "command is registered", "component renders" with no behavioral assertion.
- **Typecheck / linter tests:** anything the compiler, static types, or linter already guarantees.
- **Implementation-coupled or mock-shape tests:** mocking internal collaborators, asserting call order/counts, or asserting that a mocked vendor payload returns the mock.
- **Tautological tests:** recomputing expected values with the same formula as production code instead of asserting an independent known literal or spec example.
- **Coverage padding & horizontal slicing:** writing speculative batches of tests upfront or keeping tests just for a coverage number.

## When to run full Red → Green vs. direct verification

- **New or changed behavior**: work in vertical slices — write one failing test at the agreed seam, verify it fails for the expected reason, write the minimal code to pass, repeat. Don't add speculative features or premature refactors during the loop.
- **Trivial changes & localized fixes** (config, wiring, renames, formatting, or narrow review fixes already covered by existing tests): skip artificial Red → Green micro-cycles; apply the minimal change directly and verify with targeted tests/typechecks.
