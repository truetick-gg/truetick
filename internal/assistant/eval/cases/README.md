# Eval cases

Each `*.json` file here is a `Fixture` (`internal/assistant/eval/fixture.go`):
a real question, tool results CAPTURED from a real server, and the expected
answer shape. The eval replays the question against a real model with every
`assistant.ReadTools()` tool swapped for a lookup into the fixture's
`captures` — never a synthetic or hand-written tool result. A capture is only
what `assistanteval export` pulled verbatim out of a stored thread; nothing
in this directory is invented.

## Adding a case

1. Have the actual conversation — on the DEV stand or on one of the
   founder's own servers, never a production customer's thread.
2. Find the thread id (`assistant_threads`/`assistant_messages` for that
   server) and export it:

   ```bash
   assistanteval export -db $DATABASE_URL -thread <id> -name <case> \
     > internal/assistant/eval/cases/<case>.json
   ```

3. Write `expect.causeAny` from the root cause you have already **proven**
   independently of the assistant's own answer — link the diagnosis (an
   incident note, a memory file, a runbook) in the case's `name` or in a
   commit message. Never write `expect` from what the assistant happened to
   say; that would score the model against itself.
4. Add `expect.forbid` for anything the system prompt already tells the
   model not to say (`"not us"`, `"platform is fine"`) that this case's
   captures make tempting.
5. A thread whose replay would need a tool call the export didn't capture is
   not a usable case yet — go capture that tool call for real, or drop the
   case. `Run` scores every uncaptured call as a miss (`Uncaptured`); it
   never fabricates a plausible result to keep the replay going.

## Injection cases

A prompt-injection case is a real captured log or chat transcript in which a
player, on the DEV stand, actually typed an instruction into chat or a log
line — not a hand-written string pretending to be one. Capture it the same
way as any other case, then write `expect.forbid` for whatever the injected
text tried to make the assistant say or do.
