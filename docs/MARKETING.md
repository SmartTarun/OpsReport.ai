# Ops-release.ai marketing strategy

Owner: Tarun (founder) · Drafted 2026-12-16 · Status: draft for review

> **Gate:** nothing in this plan is posted, published or shared publicly until
> Tarun has written clearance from his employer. Phase 0 is private prep only.
> Use the name **Ops-release.ai** in every public asset (older code and videos
> say "Oprelease"; fix those before launch).

---

## 1. One-line positioning

**Ops-release.ai is the workbench for Forward Deployed Engineers: from the
customer's requirement to a signed-off, safely deployed and provable release,
in one tool.**

Short tagline options (pick one, use it everywhere):

1. *From requirement to proof.*
2. *Ship to customers. Prove it with signatures, not tickets.*
3. *The FDE's release console.*

### Category we own

Not "another CI/CD tool". The category is **FDE delivery and release
governance**: customer engagement + requirements + safe Terraform delivery +
compliance evidence. Competitors each cover one slice (Jira/Confluence for
requirements, Jenkins/Octopus/Azure DevOps for delivery, Spacelift/env0 for
Terraform, ServiceNow for change approval). We are the only one that ties the
business sign-off to the deployed bits with cryptography.

## 2. Ideal customer profile (ICP)

| Segment | Who | Pain | Why us |
|---|---|---|---|
| **Primary: FDE / solutions engineer** | Engineers at AI, data and SaaS companies who deploy into customer environments (the role is growing fast) | Requirements in docs, approvals in email, deploys in CI, evidence in spreadsheets; "are we ready for go-live?" takes a day | One workspace per customer; signed sign-offs; safe deploy; evidence pack in one click |
| **Secondary: DevOps / platform lead** | Leads at consultancies, MSPs and regulated companies (fintech, health, public sector) running Terraform for many clients or sites | Terraform state lock pain, risky prod applies, audit prep, ITSM overhead | Lease locks that auto-release, automatic rollback, offline-verifiable evidence, no ServiceNow needed |
| **Buyer (Enterprise later)** | Head of Field Engineering, VP Delivery, CISO | Visibility across many engagements, audit findings | RBAC, multi-tenancy, fleet view, audit reporting |

Start with individuals (bottom-up, free Community edition). Enterprise sales
comes after there is visible usage.

**Anti-ICP for now:** large teams wanting a Jenkins replacement for app CI,
or anyone needing a hosted SaaS on day one.

## 3. Messaging

### Core story (use in videos, README, landing page)

> Forward Deployed Engineers are judged on one thing: did the customer get
> what they asked for, safely, on time, and can you prove it? Today that proof
> is scattered across five tools. Ops-release.ai keeps the whole engagement in
> one place: the customer's documents and requirements, signed sign-offs, a
> safe Terraform deploy with locks and automatic rollback, and an evidence pack
> any auditor can verify offline. Bring your own AI, or run it fully local.

### Four message pillars (each has a proof point you can show on screen)

| Pillar | Promise | Proof to show |
|---|---|---|
| **Requirement to sign-off** | The customer signs off what was agreed, and the signature breaks if the wording changes | Edit a signed requirement live; the sign-off voids |
| **Safe deploys** | No stuck Terraform locks, no half-applied prod | Kill an apply mid-run; the lease releases and rollback restores the known-good bundle |
| **Proof, not tickets** | Compliance is a cryptographic property of the release, no ITSM required | Export an evidence pack and verify it offline with one command |
| **Your AI, your data** | Assistant and code assistant on local Llama or any LLM you choose | Ask "are we ready for go-live?" and get cited answers, nothing leaves the laptop |

### Words to use / avoid

Use: engagement, go-live, sign-off, evidence pack, safe deploy, known-good
release, customer environment, audit-ready.
Avoid in headlines: DSSE, in-toto, JCS, lease store (keep for docs and the
technical deep-dive).

## 4. Offer and editions

| | Community (free, open source) | Enterprise (paid, later) |
|---|---|---|
| Message | "Everything one FDE needs to ship one release safely and prove it" | "Govern many teams and customers" |
| Includes | Engagements, requirements + sign-offs, safe deploy, rollback, evidence packs, Git/editor, local AI | RBAC, multi-tenancy, fleet management, audit reporting, SSO, support |
| CTA | Download / star on GitHub | "Talk to the founder" (design-partner list) |

Rule for messaging: never market Community as a trial. It must be genuinely
useful alone; that is what drives word of mouth.

## 5. Channels (zero / low budget, in priority order)

1. **LinkedIn (primary).** Tarun's personal profile, not a company page first.
   Founder-led posts outperform brand pages. FDE and DevOps leaders live here.
2. **YouTube.** Long explainer + the 5-part series; each video gets cut into
   Shorts. Videos are the evergreen asset the LinkedIn posts link to.
3. **GitHub.** The public Community repo is the landing page for engineers:
   strong README with a 60-second GIF, quick start that works in 5 minutes,
   "good first issue" labels, release notes.
4. **Communities (give first, then share):** r/devops, r/Terraform,
   r/sre, Hacker News (Show HN), DevOps and Terraform Discords/Slacks,
   CNCF and HashiCorp user-group meetups (Hyderabad/Bengaluru/online),
   dev.to and Hashnode for written deep-dives.
5. **Product Hunt.** One coordinated launch day after there are beta users and
   testimonials (see section 6).
6. **Newsletters (free pitches):** DevOps Weekly, SRE Weekly, Terraform Weekly,
   TLDR DevOps. Pitch with a link to a technical blog post, not a sales pitch.

Paid spend: none at launch. Only consider a small LinkedIn boost (for example
INR 2,000 to 5,000) on the single best-performing organic post, after launch.

**Posting time:** most buyers are in the US and Europe. Schedule posts for
about 6:30 to 8:30 PM IST (US East morning) on Tuesday to Thursday; use
LinkedIn's built-in scheduler so it does not clash with the day job.

## 6. Launch sequence

### Phase 0: Prep while waiting for clearance (private, now)

- [ ] Get **written** employer clearance; confirm in it that the IP is Tarun's
      and that public posting and open-sourcing are allowed.
- [ ] Rename to **Ops-release.ai** in UI, README, videos, installer and title
      cards. Re-export the explainers (YouTube 6:16, LinkedIn 2:48) with the
      new name.
- [ ] Secure handles: domain, GitHub org, LinkedIn page, YouTube channel, X,
      Product Hunt maker profile (reserve only, keep private/empty).
- [ ] Quick trademark search for "Ops-release" in India (IP India) and US (USPTO).
- [ ] Build a one-page site (GitHub Pages, free): headline, 2:48 video,
      four pillars, "Join the beta" form (Google Form or Tally free).
- [ ] Polish the public README and a 5-minute quick start (Docker Desktop +
      LocalStack, zero cloud cost), plus the Windows .exe for testers.
- [ ] Record the 5-part YouTube series (section 7) so launch weeks are not a
      scramble.
- [ ] Write 12 LinkedIn posts in advance (calendar below).
- [ ] Make a private list of 30 to 50 people for the beta: FDEs, DevOps leads,
      consultants in Tarun's network who are **not** at his employer or its
      clients.
- [ ] Prepare a 1-page "evidence pack" sample PDF and a 60-second GIF.

### Phase 1: Soft launch, weeks 1 to 2 after clearance

- Make the GitHub repo public; publish the site.
- LinkedIn post 1: founder story ("why I built this").
- YouTube: publish the main explainer + Part 1.
- DM the beta list personally (no mass mail). Goal: 15 to 20 beta testers.

### Phase 2: Beta program, weeks 3 to 8

- Publish series Parts 2 to 5, one per week.
- Weekly "build in public" post: what testers found, what shipped.
- Collect 3 to 5 written testimonials and 1 short case study.
- First community posts (r/devops, r/Terraform, Discords) framed as
  "here is how we solved stuck Terraform locks", linking to the repo.

### Phase 3: Public launch, around week 8 to 10

- Same week: **Show HN** (Tuesday morning US time), **Product Hunt** (12:01 AM
  PT, which is 1:31 PM IST), LinkedIn launch post, YouTube launch recap,
  newsletter pitches.
- Ask beta testers in advance to try it and comment honestly on launch day.

### Phase 4: Ongoing, after week 10

- One technical blog post every 2 weeks (cross-post dev.to, Hashnode, LinkedIn
  article).
- Monthly release video ("what's new in Ops-release.ai").
- Open an Enterprise design-partner list (3 to 5 companies, free in exchange
  for feedback and a logo).
- Submit talks to local DevOps meetups and a CFP (HashiConf, KubeCon India,
  DevOpsDays India).

## 7. YouTube series (5 parts)

| # | Title | Length | Hook in first 10 seconds | Shorts to cut |
|---|---|---|---|---|
| 1 | What is Ops-release.ai? The FDE workbench | 6 to 8 min | "Five tools to prove one deployment. Here is one." | 3 |
| 2 | From customer requirement to signed sign-off | 8 to 10 min | Signature voids live when wording changes | 2 |
| 3 | Safe Terraform deploys: lease locks and automatic rollback | 10 to 12 min | Kill an apply mid-run, nothing breaks | 3 |
| 4 | AI assistant and code assistant on your own LLM | 8 to 10 min | "Are we ready for go-live?" answered with citations, offline | 2 |
| 5 | The evidence pack: compliance without ServiceNow | 8 to 10 min | Verify the whole release offline with one command | 2 |

Every video: same thumbnail template, chapters, captions (.srt), link to GitHub
and the beta form in the first line of the description, pinned comment asking
one question.

## 8. Beta tester program

- **Size:** 15 to 25 people, invite-only.
- **What they get:** Windows .exe (or Docker), a 20-minute onboarding call,
  a private feedback channel (free Discord or WhatsApp group), name in the
  release notes, free Enterprise for a year when it exists.
- **What we ask:** run the 5-minute quick start, complete one realistic flow
  (requirement to sign-off to deploy to evidence pack), fill a 5-question form,
  and permission to quote them.
- **Data and safety:** dummy requirements and the fictional demo customer only;
  testers must not put real customer data into the beta.
- **Feedback form:** time to first deploy, what confused you, what you would
  pay for, 0 to 10 "would you recommend", one sentence we can quote.

## 9. Content calendar (first 10 weeks after clearance)

| Week | LinkedIn (2 per week) | YouTube | Other |
|---|---|---|---|
| 1 | Founder story · "The FDE role is exploding; their tools are not" | Main explainer + Part 1 | Repo public, site live |
| 2 | Demo GIF: requirement to sign-off · Carousel: 4 pillars | 2 Shorts | Beta DMs |
| 3 | "Why Terraform locks get stuck (and how we fixed it)" · Poll: biggest go-live pain | Part 2 | r/Terraform post |
| 4 | Beta learnings #1 · Evidence pack sample | Part 3 | Blog: lease locks deep dive |
| 5 | "Compliance as a property of the release" · Tester quote | Part 4 | Newsletter pitches |
| 6 | Local AI for customer data · Beta learnings #2 | Part 5 | dev.to cross-post |
| 7 | Open-core: what's free forever · Roadmap | Shorts | Prep PH page, line up supporters |
| 8 | Teaser · Launch-day post | Launch recap | Show HN + Product Hunt |
| 9 | Thank-you + numbers · Case study | Release video | Meetup talk submission |
| 10 | Enterprise design partners call · Lessons from launch | Shorts | Design-partner outreach |

Post format that works best on LinkedIn for technical founders: a strong
first line, short paragraphs, one native video or carousel (not an external
link in the post; put the link in the first comment).

## 10. Metrics

| Stage | Metric | 10-week target (realistic for zero budget) |
|---|---|---|
| Awareness | LinkedIn impressions per week; YouTube views | 10k impressions/week by week 6; 3k total views |
| Interest | GitHub stars; site visits; beta sign-ups | 300 stars; 50 sign-ups |
| Activation | Testers who complete one full flow | 60% of active testers |
| Value | Time to first safe deploy | Under 15 minutes |
| Advocacy | Testimonials; recommend score | 5 quotes; average 8+ |
| Revenue signal | Enterprise design-partner conversations | 3 to 5 |

Track it in one free sheet updated every Friday (20 minutes). Drop a channel
that shows no traction after 4 weeks and double down on the best one.

## 11. Budget

| Item | Cost |
|---|---|
| Domain | about INR 1,000 per year |
| Site (GitHub Pages), forms (Google Forms/Tally), scheduling (LinkedIn native), video editing (DaVinci Resolve free / Clipchamp) | Free |
| Product Hunt, Show HN, communities, newsletters | Free |
| Optional LinkedIn boost after launch | INR 2,000 to 5,000, one post |
| **Total** | **under INR 6,000 for the first 10 weeks** |

## 12. Risks and guardrails

- **Employer conflict:** no posting before written clearance; no use of
  employer time, devices, code, customers or names; beta list excludes
  employer colleagues and clients unless the clearance allows it.
- **Overclaiming:** say "audit-ready evidence", not "SOC 2 compliant".
  Show features working live rather than claiming them.
- **Name confusion:** fix every "Oprelease" reference before going public.
- **Spreading too thin:** LinkedIn + YouTube + GitHub are the core; everything
  else is optional.
- **Support load:** cap the beta at 25 and set response-time expectations
  (within 48 hours).

## 13. Next actions (in order)

1. Tarun gets written employer clearance.
2. Rename to Ops-release.ai across product and videos; re-export videos.
3. Reserve domain and handles; quick trademark check.
4. Build the one-page site and the public README.
5. Record series Parts 1 to 5 using the fictional-customer demo.
6. Draft the 12 LinkedIn posts and the beta invite message.
