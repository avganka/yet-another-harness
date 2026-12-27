---
name: domain-modeling
description: Build and sharpen a project's domain model. Use when discussing codebase terminology, writing or editing a GLOSSARY.md, or recording or editing an ADR.
---

# Domain Modeling

Actively sharpen the domain model during analysis: challenge fuzzy terms, test boundaries with concrete edge-case scenarios, and verify assumptions against existing docs and code.

- **Locate vocabulary:** check root `GLOSSARY.md` (single context) or `GLOSSARY-MAP.md` (multi-context, pointing to per-context glossaries) plus `docs/adr/`.
- **Challenge conflicts:** if the user uses a term differently from `GLOSSARY.md`, surface the mismatch immediately and ask which meaning is intended.
- **Sharpen overloaded words:** when a term is vague (e.g., "account" meaning Customer vs. User), propose canonical terms and clarify boundaries.
- **Probe with concrete scenarios:** stress-test domain relationships against edge cases and failure modes.
- **Cross-reference with code:** check whether the implementation matches what the user stated; surface contradictions early.
- **Glossary & ADR edits:** follow role rules on whether shared `GLOSSARY.md` / `docs/adr/` files should be modified or only recorded in feature analysis. When writing or updating them on request, read `docs/agent-workflow/GLOSSARY-FORMAT.md` (pure domain definitions, zero implementation details) or `docs/agent-workflow/ADR-FORMAT.md`. Offer an ADR only when all three hold: (1) hard to reverse, (2) surprising without context, (3) result of a genuine trade-off.

## Deep Modules & Seams (Codebase Design)

Before finalizing `spec.md`, shape module boundaries so Builder does not invent shallow wrappers:
- **Prefer deep modules:** simple, narrow public interface hiding substantial internal complexity; avoid pass-through layers and tiny single-use helpers that leak internals.
- **Place seams at real boundaries:** put testable seams at public entry points (API/CLI/domain service) and external I/O boundaries, never between tightly coupled internal functions.
- **Collapse accidental fragmentation:** if two modules always change together or share hidden assumptions, propose merging or clarifying ownership in `analysis.md` before coding.
- **No speculative extensibility:** design for the agreed scenarios only; do not introduce plugin/strategy abstractions without two concrete present-day variants.
