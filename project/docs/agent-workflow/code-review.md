---
name: code-review
description: "Two-axis review of a commit range: Standards (repo conventions + Fowler smells) and Spec (fidelity to the agreed spec)."
---

Review the pinned diff along two strictly separate axes so one never masks the other:

- **Spec**: does the diff faithfully implement every requirement of the agreed spec without omissions, wrong behavior, or unrequested scope creep?
- **Standards**: does the diff follow documented project standards (`AGENTS.md`, `CONTRIBUTING.md`, `CODING_STANDARDS.md`, ADRs) plus the Fowler smell baseline below?

## Standards & Fowler smell baseline

- **Repo rules override.** Documented project conventions can be hard violations; where a repo standard endorses a pattern, suppress conflicting smells.
- **Smells are judgement calls.** Label them heuristically (e.g. "possible Feature Envy"), never as automatic blockers unless they cause real defect/maintenance harm, and skip anything linters/types already enforce.

Match the diff against:
- **Mysterious Name**: name hides purpose or content → rename clearly.
- **Duplicated Code**: same logic shape repeated across hunks/files → extract shared helper.
- **Feature Envy**: function reaches into another module's data more than its own → move closer to that data.
- **Data Clumps**: same group of fields/params travel together → bundle into a type.
- **Primitive Obsession**: raw primitive/string standing in for a domain concept with invariants → introduce a small type.
- **Repeated Switches**: same `switch`/`if`-cascade on one discriminator recurs → unify in polymorphism or a single map.
- **Shotgun Surgery**: one logical change scatters edits across many files → colocate what changes together.
- **Divergent Change**: one module changes for unrelated reasons → split responsibilities.
- **Speculative Generality**: abstractions, params, or hooks not required by the spec → delete/inline.
- **Message Chains**: brittle `a.b().c().d()` traversal → hide behind a direct method.
- **Middle Man**: wrapper that only delegates → call the target directly.
- **Refused Bequest**: subtype/implementer ignores inherited contract → prefer composition.

## Conditional Security & Sanity Check (inside Standards)

- **Security (only when diff touches auth, user input, SQL/DB, files/paths, secrets, network, or dependencies):** check injection/traversal, authz/authn bypass, untrusted input validation, secret leakage, and risky dependency changes. Cite concrete `issue → file:line`; skip this block if the diff has no security surface.
- **Test hygiene:** flag existence-only, typecheck-duplicate, tautological, or mock-shape tests added in the diff rather than rewarding test count.
- **Orthogonal sanity check (1–2 lines):** step back from the spec checklist — *would you merge this diff into production as-is? What feels fragile, surprising, or likely to break in real use?*

## Running & reporting the two axes

- Keep each axis concise (under 400 words per axis) and report `## Spec` and `## Standards` separately without merging or cross-ranking findings.
- When delegating to parallel sub-agents (for large diffs), pass each sub-agent a fresh context with the exact `BASE..RESULT` diff/commits:
  - **Spec brief**: agreed spec + instruction to verify every criterion, flag missing/wrong behavior and scope creep, and cite spec lines.
  - **Standards brief**: list of repo standard files + the Fowler smell baseline above + instruction to cite `rule → file:line` and separate hard breaches from judgement calls.
- End each axis with total findings and its single highest-priority issue (or reasoned clean pass).
