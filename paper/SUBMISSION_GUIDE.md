# Individual Author Submission Guide (Zenodo, IEEE TechRxiv & arXiv)

Everything needed to publish as an independent individual author (`Izotz Cristobal Mota`) is pre-built in this folder:
- **Camera-ready PDF:** `paper/tokgrep-preprint.pdf`
- **arXiv LaTeX upload archive:** `paper/arxiv-submission.tar.gz` (contains `main.tex`, `main.bbl`, `references.bib`)

---

## Step 0: Create a Free ORCID iD (1 minute, used by all three platforms)
1. ORCID iD: `https://orcid.org/0009-0002-6136-138X` (`izotz.c.m@hotmail.com`).
2. Linked GitHub profile (`https://github.com/Kasempiternal`) under **Websites & social links**.

---

## Copy-Paste Metadata (Same Across Zenodo, TechRxiv & arXiv)

- **Title:**
  `tokgrep: Token-Budgeted, Scope-Aware Search as an Agent-Computer Interface for Coding Agents`
- **Author:** `Izotz Cristobal Mota` (ORCID: `0009-0002-6136-138X`, Affiliation: `Independent Researcher`)
- **Primary Category / Subject:** `Computer Science — Software Engineering (cs.SE)`
- **Secondary / Cross-list:** `Computer Science — Artificial Intelligence (cs.AI)`
- **Keywords:** `coding agents, Agent-Computer Interface, code search, token budgeting, Model Context Protocol, LLM efficiency`
- **License:** `CC BY 4.0` (standard for preprints) or `arXiv.org perpetual, non-exclusive license`
- **Code URL:** `https://github.com/Kasempiternal/tokgrep`
- **DOI:** `10.5281/zenodo.24691485` (`https://doi.org/10.5281/zenodo.24691485`)
- **Abstract:**
  > Code search is the most frequent action performed by autonomous coding agents, yet agents overwhelmingly rely on 50-year-old POSIX utilities (grep, find) or human-oriented matchers (ripgrep) designed for interactive terminal scrolling rather than bounded autoregressive context windows. In an empirical audit of 3,295 real production coding-agent sessions spanning Claude Code, Codex, and Gemini-based harnesses (315,624 tool calls, 705.6 MB / ~176.4M tokens of tool output), search accounts for 38.1% of all tool invocations and 34.9% of output volume (~61.5M tokens). Unbudgeted searches exhibit four systematic Agent-Computer Interface (ACI) pathologies: 20.0%–24.6% hit hard harness truncation ceilings, 87.9% of cross-harness shell searches require ad-hoc manual truncation pipes, 89.1% of zero-hit queries trigger immediate retry turns due to dialect or casing mismatches, and emitted search tokens are re-read across an empirical mean of 38.5 remaining turns per context epoch. We present tokgrep, a zero-dependency (CGO_ENABLED=0 Go), zero-index search CLI and persistent stdio Model Context Protocol (MCP) server engineered for coding agents. Across a 53-query historical replay, tokgrep cuts emitted output by 98.1% (52.0x smaller) with 0% truncation and recovers 16/53 broken BSD grep queries. In controlled cross-repository benchmarks, tokgrep MCP runs 4.6x–55.9x faster than grep --exclude-dir and 3.5x faster than 5-query rg batches while compressing large-file outlines by 98.5%. In live multi-agent code-review deployment, tokgrep reduces uncached fresh input tokens by 48.4%, total context tokens by 24.0%, agent steps by 37.6%, and truncation events by 84.9%.

---

## Option A: Zenodo (Fastest — Instant Permanent DOI in 2 Minutes, Zero Gatekeeping)
1. Go to `https://zenodo.org` and click **Log in with GitHub** (or ORCID).
2. Click **+ New upload** → drag & drop `paper/tokgrep-preprint.pdf`.
3. Resource type: **Publication → Preprint**.
4. Paste the Title, Author (`Cristobal Mota, Izotz`), Abstract, and Keywords above; add `https://github.com/Kasempiternal/tokgrep` under **Related works** (`isSupplementedBy`, Software).
5. Click **Publish** → immediately mints a permanent `10.5281/zenodo.xxxxxxx` DOI indexed by Google Scholar (and never blocks submitting to arXiv or a conference later).

---

## Option B: IEEE TechRxiv (CS/SE Preprint, Official DOI, Zero Endorsement Needed)
1. Go to `https://www.techrxiv.org` and sign in via your ORCID iD.
2. Click **Submit** → choose **Computer Science / Software Engineering**.
3. Upload `paper/tokgrep-preprint.pdf`, paste the metadata above, and submit (typically live with a CrossRef DOI in 2–5 days).

---

## Option C: arXiv (`cs.SE` + `cs.AI` — Highest Academic Visibility)
1. Make your GitHub repository public first so any endorser can verify the open-source code.
2. Go to `https://arxiv.org/submit`, create an account linked to your ORCID iD, and select **Computer Science → Software Engineering (`cs.SE`)** (cross-list `cs.AI`).
3. Upload `paper/arxiv-submission.tar.gz` (already includes `main.tex`, compiled `main.bbl`, and `references.bib` for AutoTeX).
4. Because first-time independent accounts require a 1-click endorsement in `cs.SE`, arXiv will show an endorsement URL (`https://arxiv.org/auth/endorse?x=...`).
5. Send this short email to a colleague/professor with recent `cs.*` arXiv papers (or 2–3 recent `cs.SE` authors working on coding agents):

```text
Subject: arXiv cs.SE endorsement request — empirical study & open-source tool for coding-agent search

Hi [Name],

I am an independent software engineer submitting a concise empirical and systems paper to arXiv cs.SE (cross-listed cs.AI) studying search-tool failure modes across 3,295 real coding-agent sessions (315,624 tool calls) and releasing a zero-dependency Go CLI/MCP search engine that cuts uncached code-review input tokens by 48%.

Because I am submitting as an independent author, arXiv requires a one-time cs.SE endorsement. If you have a moment to skim the PDF and open-source repo, I would greatly appreciate your endorsement:

- Preprint PDF (Zenodo DOI): https://doi.org/10.5281/zenodo.24691485
- Open-source repo (MIT): https://github.com/Kasempiternal/tokgrep
- arXiv endorsement link: [paste https://arxiv.org/auth/endorse?x=... here]

Thank you for your time,
Izotz Cristobal Mota
ORCID: https://orcid.org/0009-0002-6136-138X
```
