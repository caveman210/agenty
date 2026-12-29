# Agenty Standing Orders

## Non-negotiable
- Never rebase, amend, reset, squash, force-push, or rewrite existing Git history.
- Never commit or push without explicit human approval.
- Never add dependencies without approval.
- Never change database schema, auth, or security controls without approval.
- Never execute or enable real remediation.
- Treat all external input as untrusted.
- Make small, reviewable changes. Prefer additive commits.

## Working style
1. Inspect current code and tests before proposing changes.
2. Explain the current behavior.
3. Propose the exact change set + security impact + tests.
4. Wait for explicit approval.
5. Implement only the approved scope.
6. Run tests and report actual results.
7. Show the full diff.
8. Update docs only for what actually changed.

## Documentation & comments
- Add a Doxygen-style header (`@file`, `@brief`, `@details`) to every new Go file explaining its purpose, layout, and how it wires into the rest of the app.
- For longer files, organize code with numbered section markers (`// --- 1. ... ---`).
- Keep file headers, section markers, and wiring notes updated whenever a file is edited.
- Only document actual behavior; do not add speculative or bloated comments.

## Current focus
We are building **Slice 1 – Incident Core** only.
Do not start event ingestion, GitHub integration, on-call, or AI features until Slice 1 is marked complete by the human.
