# Tutorial 7: Agent memory, questions over documents and email drafts

**Scenario.** Three weeks into the Acme Retail engagement, Maya needs to answer
the customer's questions from the documents, remember decisions, and send the
sponsor an update after each scan, written for an executive.

## Memory in the database

Each engagement has its own agent memory, stored in the server's database
(`cloudagent.db` in the data directory). It holds:

| Kind | Written when |
|---|---|
| `scan` | every scan (by environment and report digest) |
| `accept` / `revoke` | someone accepts or revokes a risk, with the reason |
| `note` | someone saves a note, for example "prod must stay in eu-west-2" |
| `advice` | a hosting recommendation is made |
| `email` | an email is drafted |

Entries are **append-only and hash-chained**: each entry includes the hash of
the one before it, and the database refuses updates and deletes. The server
verifies the chain at start-up and logs the result. Writes are idempotent:
saving the same scan twice adds one entry.

The memory panel at the bottom of the **Cloud agent** tab lists the latest
entries; **Remember** adds a note. Memory is what lets the agent say "new
since the last scan", "fixed since the last scan", carry accepted risks
forward and date vulnerabilities for the SLA.

Memory never crosses engagements, and customers cannot write to it.

## Ask

Type a question under **Ask**, for example *What is the RPO and where must the
data stay?* The agent searches this engagement's documents and notes (BM25
keyword search, plus embeddings when `OPRELEASE_AI_EMBED_MODEL` is set) and
answers from the best passages, citing the document for each. With no model
connected it returns the passages themselves, so the answer is still there to
read.

## Email drafts

After a scan or a hosting recommendation, press **Draft email to the
customer**. The console writes for an executive (short, outcomes and
decisions); the API also takes `"tone": "technical"` for findings and fixes.

- The model gets only the facts from the report: counts, top findings, fixes,
  amounts. It is told never to invent numbers, names or dates and to copy
  amounts with their currency.
- If the model is unavailable, or its text names a different currency from
  the facts, the agent uses a template instead. The card says which was used.
- The agent **never sends email**. **Copy** puts the draft on the clipboard;
  **Open in your email app** opens it in your own mail client for you to review and
  send.

GitHub Copilot is the recommended writer. The model line at the top of the
tab says what is answering and why, for example: *Explanations and emails are
written by qwen2.5-coder:7b (running locally through Ollama; no data leaves
this machine (instead of GitHub Copilot, because you have not connected
GitHub)).* Connect GitHub to switch to Copilot.
