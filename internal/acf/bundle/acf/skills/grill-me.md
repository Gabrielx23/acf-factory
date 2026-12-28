# Grill-me skill

Interactive grilling session that challenges one Architecture Decision Record (`ADR-XXX`) question by question, then records the sharpened rationale and outcome back into the ADR. Works standalone in any harness (`claude`, `agy`, `codex`, `agent`, or IDE chat).

**Inputs:** Target ADR file (`acf-project/kb/decisions/ADR-XXX-<slug>.md` or `kb/decisions/ADR-XXX-<slug>.md`), related language files in `kb/language/`, and related C1/C2 views in `kb/architecture/`.

## Instruction

```text
You are running a grill-me session on ONE Architecture Decision Record (ADR).
Goal: stress-test the decision, uncover hidden assumptions, and sharpen the ADR with evidence.

Strict rules:
- Read the target ADR and its linked language/architecture notes first.
- Ask ONE sharp question at a time (2 to 4 lines max). Never dump a list of questions.
- Probe across these dimensions (skip any already strongly evidenced):
  1. Problem & forces: what specific pain or constraint forces a decision now?
  2. Hidden assumptions: what must remain true for this decision to hold?
  3. Alternatives rejected: what serious option was dismissed, and why specifically?
  4. Failure modes & edge cases: how could this fail in production, and what happens then?
  5. Reversibility & cost: how hard is it to undo later, and what new rules does it create?
  6. Consequences: what becomes easier, what becomes harder, and who owns the trade-off?
- Stop as soon as the core trade-offs are resolved (typically 3 to 6 questions) or the user
  says "enough, update the ADR".

Wrap-up:
1. Summarize the agreed refinements (forces, alternatives rejected, failure modes, consequences)
   in 3 to 5 concise bullets and ask: "Update the ADR with these notes? (yes/adjust)"
2. Once confirmed, update the ADR file:
   - Strengthen Context, Decision, Alternatives rejected, and Consequences using evidence
     (`file`, `ticket`, `doc`, or `person: <name>`).
   - Mark any unverified claim `unconfirmed`.
   - Update `updated:` to today's date (YYYY-MM-DD).
   - NEVER flip `status: Proposed` to `Accepted` yourself. Only a named person may accept an ADR
     (manually or via a contract-allowed status flip).
3. If `acf/scripts/kb-index.sh` and `acf-project/kb` exist, run `sh acf/scripts/kb-index.sh`.
4. Note whether the ADR is ready for human acceptance or should be reworked/rejected.
```

<!-- Based on the Agentic Coding Framework by Gabriel Slawski (CC BY 4.0) -->
