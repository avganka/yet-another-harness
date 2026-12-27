---
name: to-spec
description: "Synthesize the agreed context and codebase understanding into a feature spec."
disable-model-invocation: true
---

Synthesize the current conversation context and verified codebase facts into the project's spec template. Do NOT start a new interview round during synthesis.

## Process

1. Verify current codebase state if anything remains unchecked. Use the project's `GLOSSARY.md` vocabulary consistently and respect `docs/adr/` decisions in the touched area.
2. Choose test **seams** at the highest public interface possible:
   - Prefer existing seams over new ones; aim for the fewest seams needed (ideally one).
   - For each seam, state in one line what observable behavior it verifies and what remains outside coverage, and confirm with the user together with the spec.
3. Record concrete architectural, module-interface, schema, and contract decisions clearly:
   - Avoid brittle code dumps that go stale; include a compact type/state/schema shape only when a prototype or contract expresses a decision more accurately than prose.
   - Keep acceptance criteria testable and distinct, and explicitly list out-of-scope boundaries.
