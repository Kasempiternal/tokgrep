# Individual Author Submission Guide (Zenodo, IEEE TechRxiv & arXiv)

Everything needed to publish as an independent individual author (`Izotz Cristobal Mota`) is pre-built in this folder (`v1.5.0`):
- **Camera-ready PDF:** `paper/tokgrep-preprint.pdf`
- **arXiv LaTeX upload archive:** `paper/arxiv-submission.tar.gz` (contains exact 3 members: `main.tex`, `main.bbl`, `references.bib`)

---

## Step 0: Author Identity (ORCID)
1. ORCID iD: `https://orcid.org/0009-0002-6136-138X` (`izotz.c.m@hotmail.com`).
2. Linked GitHub profile (`https://github.com/Kasempiternal`) under **Websites & social links**.

---

## Copy-Paste Metadata (arXiv Abstract Strictly < 1,920 Chars)

- **Title:**
  `tokgrep: Token-Budgeted, Scope-Aware Search as an Agent-Computer Interface for Coding Agents`
- **Author:** `Izotz Cristobal Mota` (ORCID: `0009-0002-6136-138X`, Affiliation: `Independent Researcher`)
- **Version:** `1.5.0`
- **Primary Category / Subject:** `Computer Science - Software Engineering (cs.SE)`
- **Secondary / Cross-list:** `Computer Science - Artificial Intelligence (cs.AI)`
- **ACM-class:** `D.2.3; H.3.3; I.2.m`
- **Keywords:** `coding agents, Agent-Computer Interface, code search, token budgeting, Model Context Protocol, LLM efficiency`
- **License:** `CC BY 4.0`
- **Code URL:** `https://github.com/Kasempiternal/tokgrep`
- **Concept DOI (all versions):** `10.5281/zenodo.24691484` (`https://doi.org/10.5281/zenodo.24691484`)
- **Version 1.5.0 DOI (latest):** `10.5281/zenodo.25086240` (`https://doi.org/10.5281/zenodo.25086240`)
- **Version 1.1.0 DOI (archived):** `10.5281/zenodo.24691485` (`https://doi.org/10.5281/zenodo.24691485`)
- **arXiv v2 Replacement Comment (once v1 is announced):**
  `v2 (tokgrep v1.5.0): add repo-relative public 4-language recall/ablation/tiktoken calibration (ripgrep, gh-cli, fastapi, vite; N=2,615 rg-visible symbols, N=968 clipped vs rg and skilled rg -m 3 under strict 4,800 B hard-cap parity), public W1-W7 with skilled rg/git-grep baselines, and 156 controlled trajectories (108 SWE-bench_Verified across Sonnet 5.5 & Opus 5.5 + 48 4-arm public OSS audits including post-hoc 4K server-side MCP budget capping) isolating the MCP Schema Tax, live caller-accuracy drop, and budget-knob inflation. Code and JSON data at https://github.com/Kasempiternal/tokgrep`
- **Abstract (1,825 characters, under arXiv's 1,920-character limit):**
  > Coding agents spend a large share of tool calls on repository search, yet POSIX grep, find, and ripgrep (rg) emit unranked, unbounded stdout. Across 3,295 workstation sessions (D1: 315,624 calls, 705.6 MB), search represented 38.1% of calls, 34.9% of volume, and 87.9% manual piping; in a 186-session audit (D2), 20.1% of shell searches exceeded the 45 KiB cap. We present tokgrep (v1.5.0), a zero-dependency Go CLI and stdio MCP server with definition-first salience ranking, soft token budgets, enclosing scopes (-s), batched line-numbered slices (slice), server-side MCP budget caps, and zero-hit fallbacks. Across four pinned public repositories (ripgrep/Rust, gh-cli/Go, fastapi/Python, vite/TypeScript; 2,615 rg-visible symbols >=10 hits, 968 clipped >4,800 B with repo-relative paths), tokgrep lifts clipped definition recall from 45.1% (rg) and 48.1% (skilled rg -m 3) to 91.2%, identical under a strict 4,800 B hard cap (McNemar p=1.4e-106) at equal mean proxy cl100k_base tokens (1,271 vs. 1,276), while cutting BPE tokens 19.2%-92.3% on skilled scope/batch (W3-W4) and 90.4%-95.9% on repo maps (W7). Across 156 controlled trajectories with identical built-in tools and non-LLM oracles (108 SWE-bench_Verified runs on Sonnet/Opus 5.5 + 48 4-arm public OSS audits), post-hoc zero-schema CLI showed no significant resolve difference (91.7% vs. 94.4%, n=36, p=1.0) and lowered output tokens 13.2% (nominal task-clustered p=0.039) at cost parity (+0.2%). Eager 6-tool MCP adds +1.8K tok/turn schema overhead, lowered OSS caller accuracy in 4/4 repos (-5.6%, uncorrected replicate p=0.014), and saw budget_tokens>=6K inflation in 17/24 runs; zero-schema CLI beat uncapped MCP in 4/4 repos (-27.2% ctx, p=0.021; -17.4% cost, p=0.016). Over 3,676 production calls, 0 outputs exceeded 45 KiB (66.8% net capped compression).

---

## Publishing a New Version on Zenodo (`v1.5.0`)
1. Log in at `https://zenodo.org/records/24691485`.
2. Click **New version** in the right-hand **Versions** panel.
3. Delete the old `tokgrep-preprint.pdf` from the draft and upload the new `paper/tokgrep-preprint.pdf`.
4. Update **Version** to `1.5.0`, **Publication date** to today, and paste the updated Abstract above.
5. Click **Publish**: Zenodo archives `1.1.0` (`24691485`), mints a new version DOI for `1.5.0`, and automatically points the Concept DOI (`10.5281/zenodo.24691484`) to `v1.5.0`.

---

## Updating arXiv (`v2` After `v1` Announcement)
1. Wait until pending moderation on `submit/8457130` completes and assigns the permanent `arXiv:2612.xxxxx` ID (replacing while `on hold` resets the moderation queue).
2. From `https://arxiv.org/user/`, click **Replace** on the announced paper.
3. Upload `paper/arxiv-submission.tar.gz`, paste the updated Abstract and **arXiv v2 Replacement Comment** above, verify both **View PDF** and **View HTML**, and submit.
