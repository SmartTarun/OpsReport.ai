# Tutorial 8: Agent-to-agent skills

**Scenario.** A release manager wants one answer to "can storefront 1.15 go
out?", combining test quality from the QE agent with infrastructure risk from
the cloud agent. Neither agent should know the other's internals.

## Skills and cards

Each agent publishes a **card**: its name, edition (community or enterprise)
and skills, each with a description, input and output. List them with the
registry, or call any skill over the API:

```
POST /api/engagements/{id}/cloud-agent/skills/{skill}
```

| Agent | Skill | Does |
|---|---|---|
| cloud | `cloud.scan` | Security, vulnerability, cost and anomaly review |
| cloud | `cloud.vulns` | Vulnerability report for a scan |
| cloud | `cloud.extract` | BRD or SOW to requirements, and indexes the document for search |
| cloud | `cloud.advise` | Hosting recommendation (hands off to `cloud.extract`) |
| cloud | `cloud.email` | Email draft |
| cloud | `cloud.ask` | Question over the engagement's documents |
| cloud | `cloud.remember` | Save a note |
| qe | `qe.metrics` | Quality metrics and gate |
| qe | `qe.readiness` | Quality plus infrastructure (hands off to `cloud.scan`) |
| fleet (Enterprise) | `fleet.posture` | Posture across many customers |

## A hand-off

`qe.readiness` computes quality itself, then hands the `cloud` part of its
input to `cloud.scan` through the registry. The result carries a **trace** (shortened here):

```json
{
  "skill": "qe.readiness",
  "output": { "quality": { "pass": false, "score": 45 }, "cloud": { "score": 0 }, "ready": false },
  "trace": [
    { "from": "person:maya", "skill": "qe.readiness", "took": 41000000 },
    { "from": "qe.readiness", "skill": "cloud.scan", "took": 12000000 }
  ]
}
```

## Guard rails

- **Same engagement.** A hand-off keeps the caller's engagement and person;
  an agent cannot reach another customer's memory or documents.
- **Depth and loops.** A chain stops at 6 hops, and a skill cannot call
  itself again further down the same chain.
- **Clear errors.** An unknown skill, bad input, too deep or a loop each
  return a distinct error.
- **Open core.** Community skills live in `core/`; the fleet view lives in
  `enterprise/fleet` and registers only in the Enterprise edition. A build
  check enforces that `core/` never imports `enterprise/`.

## Writing a new agent

Implement a `Card()` with your skills and register it at start-up in
`core/cmd/oprelease-server/main.go`. Inside a skill, `c.Handoff(ctx, "cloud.scan", "infrastructure check", input)`
calls another agent and adds the hop to the trace.
