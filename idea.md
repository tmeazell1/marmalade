**This is extremely feasible, and your existing media server setup is particularly well suited to an AI agent.** Almost every application you're using has an API, which means an agent wouldn't need to imitate you clicking around in browser windows. It could communicate directly with your applications, investigate problems, and perform maintenance.

Given your experience with Python, data engineering, AWS Lambda, orchestration, and automation, I actually think this would be a great personal engineering project for you. You could start with a relatively simple agent and gradually build it into an autonomous media server administrator.

## **1. What your AI agent could do**

| Capability                 | Example                                                        | Difficulty |
| -------------------------- | -------------------------------------------------------------- | ---------- |
| Natural language requests  | "Add Season 3 of Abbott Elementary"                            | Easy       |
| Download monitoring        | Detect stalled or failed downloads                             | Easy       |
| Download recovery          | Retry failed downloads or search for alternatives              | Moderate   |
| Import verification        | Verify completed downloads actually reached Jellyfin           | Easy       |
| Metadata validation        | Compare episode titles between Sonarr and Jellyfin             | Moderate   |
| Metadata repair            | Correct wrong provider IDs and refresh metadata                | Moderate   |
| Storage management         | Identify orphaned files and duplicate downloads                | Moderate   |
| Server diagnostics         | Investigate errors across application logs                     | Moderate   |
| Automated maintenance      | Run periodic checks and resolve known problems                 | Moderate   |
| Autonomous troubleshooting | Investigate unfamiliar errors, formulate and execute solutions | Advanced   |

Imagine being able to message your agent:

> Why hasn't the latest episode of Abbott Elementary shown up in Jellyfin?

The agent could check Sonarr, discover that SABnzbd completed the download but Sonarr failed to import it, inspect the directory, determine why the import failed, and either fix it or ask you to approve a proposed solution.

That's a particularly good use case for an AI agent because troubleshooting often involves reasoning across multiple independent systems.

## **2. What the architecture would look like**

I'd build a hybrid system combining an LLM-powered agent with traditional Python automation. You don't need AI making every decision — use it where reasoning and interpreting requests are valuable, and use deterministic code for predictable operations.

The best part is that you wouldn't necessarily need to install anything else on Ultra.cc. The agent could run entirely on a separate machine and communicate with your server remotely through HTTPS APIs.

## **3. There are already open-source projects for this**

I found a couple of projects that implement parts of exactly what you're describing.

[Davide Baldelli — Developer](https://images.openai.com/static-rsc-4/IqhF3gpeSNQDcqhn6KOfFYFLMTYbhvnI797dVDQ5OOm3LzEl_KbMASbron8FYxJXdNag3JyjZbTuMEBfgI5QdDi2kfYVg02wu_wpG7a5cufYNOan90y_URurnZB9FC9QyU60zxrsi1Rk4J3xOXbdLpvrFW7DrLJb52h0scCpmek?purpose=inline)

**arrstack-mcp**

An MCP server supporting Sonarr, Radarr, Jellyfin, Prowlarr, SABnzbd and qBittorrent. It already exposes tools for searching and adding shows, inspecting download queues, pausing and resuming downloads, and checking libraries.

[GitHub repository](https://github.com/CT4nk3r/arrstack-mcp?utm_source=chatgpt.com)&#x20;

[image](https://www.google.com/s2/favicons?domain=https://github.com\&sz=32)

GitHub



[Rust Icon and Logo Set for Modern Design](https://images.openai.com/static-rsc-4/Eu5H7kyjXD7k0tMZjQITPwG0PFUw0qtccggoSxWF7aRN7wl5oxkGoWgk8FMwU0ADWRjFbwUrfJvD_AxLH0PREnS6HgVd-cFyXxCRVfHPBSzUzBbRlkzcKi7B2eTetqxlS1ciInFFMFDVD1zxLCBaGcYo2UmhQ08RR1VFdUt8Gtw?purpose=inline)

**Yarr**

A Rust-based MCP server and CLI that exposes a broad set of media-management APIs, including configurable tools and reusable automation scripts.

[GitHub repository](https://github.com/dinglebear-ai/yarr?utm_source=chatgpt.com)&#x20;

[image](https://www.google.com/s2/favicons?domain=https://github.com\&sz=32)

GitHub



These could save you considerable development time. I haven't audited their code or security, though, so I would review them before granting access to your server.

### **What is MCP?**

Model Context Protocol is a standardized way of exposing external tools to AI models. Rather than hardcoding every API call into your agent, you expose functions that the AI can discover and invoke.

For example, you could expose a set of tools such as:

```
get_download_queue()get_failed_imports()get_episode_metadata(series_id)compare_episode_metadata(series_id)refresh_series_metadata(series_id)retry_failed_download(download_id)add_series(tvdb_id)check_server_health()
```

The LLM determines which tools to call based on your request, and your Python code handles actually executing them.

MCP is particularly attractive because you could reuse your tools across different AI models and compatible clients without rewriting your entire integration.

## **4. Technology stack I would recommend for you**

Given that you already work with Python, AWS, infrastructure as code, and orchestration, I'd lean toward this stack.

| Component               | Recommended technology                       |
| ----------------------- | -------------------------------------------- |
| Programming language    | Python                                       |
| LLM                     | OpenAI API or Anthropic API                  |
| Agent framework         | OpenAI Agents SDK or LangGraph               |
| Tool integration        | FastMCP                                      |
| HTTP requests           | httpx                                        |
| Data validation         | Pydantic                                     |
| State and audit history | SQLite                                       |
| Scheduled maintenance   | APScheduler or EventBridge                   |
| User interface          | Discord bot                                  |
| Filesystem inspection   | Paramiko / SFTP                              |
| Testing                 | pytest                                       |
| Deployment              | Docker                                       |
| CI/CD                   | GitHub Actions or GitLab CI                  |
| Secrets                 | Environment variables or AWS Secrets Manager |

You don't need all of this initially. Python, an LLM API, and `httpx` are sufficient for a basic proof of concept.

## **5. Connecting to your existing applications**

Each application would have its own Python API client.

| Application | API documentation                                                                   | Authentication         |
| ----------- | ----------------------------------------------------------------------------------- | ---------------------- |
| Sonarr      | [API docs](https://sonarr.tv/docs/api/?utm_source=chatgpt.com)                      | API key                |
| Radarr      | [API docs](https://radarr.video/docs/api/?utm_source=chatgpt.com)                   | API key                |
| Jellyfin    | [API docs](https://api.jellyfin.org/?utm_source=chatgpt.com)                        | API token              |
| SABnzbd     | [API docs](https://sabnzbd.org/wiki/advanced/api?utm_source=chatgpt.com)            | API key                |
| qBittorrent | [WebUI API](https://github.com/qbittorrent/qBittorrent/wiki?utm_source=chatgpt.com) | Session authentication |
| Prowlarr    | [API docs](https://prowlarr.com/docs/api/?utm_source=chatgpt.com)                   | API key                |
| TheTVDB     | [API docs](https://thetvdb.github.io/v4-api/?utm_source=chatgpt.com)                | API token              |

Ultra.cc also provides documentation for connecting your existing services to each other, including their URL paths and authentication requirements.&#x20;

[image](https://www.google.com/s2/favicons?domain=https://docs.ultra.cc\&sz=32)

Ultra.cc Documentation+1



For example, a simple Sonarr integration could look like this:

```
import osimport httpxSONARR_URL = os.environ["SONARR_URL"].rstrip("/")SONARR_API_KEY = os.environ["SONARR_API_KEY"]async def get_download_queue():    async with httpx.AsyncClient(timeout=30) as client:        response = await client.get(            f"{SONARR_URL}/api/v3/queue",            headers={"X-Api-Key": SONARR_API_KEY},            params={                "page": 1,                "pageSize": 100,                "includeUnknownSeriesItems": True            }        )        response.raise_for_status()        return response.json()
```

Once you expose that function to an LLM, you could ask questions like:

- What am I downloading right now?
- Are any downloads stuck?
- Are there any failed imports?
- Which episodes am I missing?

The AI would call the function and interpret the returned data rather than guessing.

## **6. Example: How your agent could have solved the SpongeBob issue**

This is actually an excellent real-world test case for your project.

SIMULATED AGENT INTERACTION

**You:** Something is wrong with my SpongeBob episodes. Can you investigate?

Retrieved Sonarr episode records

Retrieved Jellyfin episode records

Compared filenames and provider IDs

Inspected series display-order settings

**Media Agent**

I detected an episode-order mismatch between Sonarr and Jellyfin.

Expected S02E09

**Dying for Pie**

Actual Jellyfin title

**Nature Pants / Opposite Day**

Display order

Absolute

Recommended change

Aired

Your video files appear to be named correctly. I recommend updating the series display order and refreshing its metadata.

Awaiting approval

Approve repair

Cancel

You could even create a scheduled metadata quality check that compares Sonarr's records against Jellyfin's records for your entire library.

That would be very similar to a data quality pipeline at work.

Your core comparison dataset could look something like:

| Series            | Episode | Expected title  | Jellyfin title  | Status |
| ----------------- | ------- | --------------- | --------------- | ------ |
| SpongeBob         | S02E08  | Squid's Day Off | Squid's Day Off | Pass   |
| SpongeBob         | S02E09  | Dying for Pie   | Christmas Who?  | Fail   |
| SpongeBob         | S02E10  | Imitation Krabs | Dying for Pie   | Fail   |
| Abbott Elementary | S02E01  | Development Day | Development Day | Pass   |

The agent could detect patterns in these failures, like an entire season being offset by one episode, rather than treating every mismatch as an independent problem.

You'd want to match records by external series IDs, episode numbers and provider IDs rather than titles alone, since titles can legitimately differ between providers.

## **7. Automated monitoring and self-healing**

This is where the project gets especially interesting. You could build a self-healing media pipeline.

Here are some monitoring rules you could implement:

| Check                                        | Automated response                         |
| -------------------------------------------- | ------------------------------------------ |
| Download has made no progress for 60 minutes | Investigate client status and availability |
| Download completed but not imported          | Inspect Sonarr import errors               |
| Imported file not visible in Jellyfin        | Trigger library scan                       |
| Jellyfin metadata differs from Sonarr        | Generate metadata discrepancy report       |
| Unrecognized series appears in Jellyfin      | Compare folder names and provider IDs      |
| Indexer is repeatedly failing                | Test connectivity and notify you           |
| Storage exceeds 90%                          | Generate storage cleanup recommendations   |
| Application becomes unreachable              | Retry connection and send an alert         |

Most of these checks don't require an LLM at all. You could run them every 15 minutes using Python and only invoke the AI when an anomaly requires investigation.

This makes the system cheaper, faster and more reliable.

## **8. How I would structure the repository**

```
media-agent/
├── agent/
│   ├── orchestrator.py
│   ├── prompts.py
│   └── permissions.py
├── clients/
│   ├── sonarr.py
│   ├── radarr.py
│   ├── jellyfin.py
│   ├── sabnzbd.py
│   ├── qbittorrent.py
│   ├── prowlarr.py
│   └── sftp.py
├── tools/
│   ├── metadata.py
│   ├── downloads.py
│   ├── library.py
│   └── diagnostics.py
├── monitors/
│   ├── download_health.py
│   ├── import_health.py
│   ├── metadata_quality.py
│   └── storage_health.py
├── workflows/
│   ├── repair_metadata.py
│   └── recover_import.py
├── interfaces/
│   ├── discord_bot.py
│   └── mcp_server.py
├── tests/
├── config.yaml
├── .env.example
├── Dockerfile
└── pyproject.toml
```

I'd keep API clients independent of the AI agent. That way, every function remains independently testable, and your scheduled workflows can use the same code as the agent.

## **9. Where would you host it?**

You have several options.

**Your Windows desktop — best for development**

Run Python locally and connect remotely to Ultra.cc. No additional hosting costs. The downside is that the agent won't run when your computer is off.

**AWS Lambda — best for scheduled monitoring**

Use EventBridge to invoke health checks, Lambda for execution, and DynamoDB for persistent state. A good fit for your existing AWS experience, although an always-connected Discord bot isn't a natural fit for Lambda.

**Small VPS — best for the complete agent**

Run a Docker container continuously, including your Discord bot, scheduled tasks and local database. A small inexpensive VPS should be sufficient.

**Ultra.cc itself**

Potentially possible, depending on your hosting plan and its restrictions on custom persistent processes. I wouldn't assume you have root or Docker access, and I would check their policies before hosting the agent there.

## **10. Give your agent different levels of autonomy**

I would be particularly careful here because your agent would potentially have access to your entire downloaded media collection.

**Level 1 — Always allowed**

Read queues, inspect logs, compare metadata, check storage, inspect filenames and report issues.

**Level 2 — Automatic with validation**

Trigger library scans, retry eligible failed operations, refresh application state and execute approved recovery workflows.

**Level 3 — Require confirmation**

Add media, replace metadata, remove failed downloads, change monitoring preferences and move files.

**Level 4 — Restricted**

Permanently delete media, modify credentials, change global configurations or execute arbitrary shell commands.

Enforce these permissions in Python, not just in the LLM's system prompt.

Also, keep API credentials out of the model's context, redact secrets from logs, restrict the Discord bot to your account, and treat filenames and application log messages as untrusted data. They could potentially contain prompt-injection instructions.

## **11. Development roadmap**

Based on your software development experience, I'd estimate a basic functional agent could be built over a weekend, with a more sophisticated version taking several weeks of spare-time development.

## **1**

**Phase 1 — API integrations**

3–5 hours

Connect Sonarr, Jellyfin and SABnzbd. Build read-only Python functions to retrieve application state.

## **2**

**Phase 2 — Conversational agent**

3–6 hours

Integrate an LLM with tool calling. Build a command-line chat interface. Get it answering questions about your actual server.

## **3**

**Phase 3 — Metadata quality and diagnostics**

5–10 hours

Build cross-application comparisons, failed-import detection and episode validation.

## **4**

**Phase 4 — Actions and self-healing**

8–15 hours

Implement write operations, approval workflows, recovery runbooks, retry limits and post-action validation.

## **5**

**Phase 5 — Deployment**

4–8 hours

Discord integration, scheduled checks, Docker deployment, CI/CD and persistent audit logs.

## **12. Estimated running costs**

Estimated monthly operating cost

# **$2.70/month**

AI investigations per day

**10**

Input price ($/1M tokens)

Output price ($/1M tokens)

Hosting

Existing desktop — $0/mo

Budget VPS — $5/mo

VPS — $10/mo

LLM expenses

**$2.70**

Hosting expenses

**$0.00**

Illustrative pricing, assuming 10,000 input and 2,000 output tokens per investigation. Actual model pricing and usage will vary. Excludes your existing Ultra.cc subscription.

Your ChatGPT Plus subscription does not include general-purpose OpenAI API credits, so API usage would be billed separately.

## **13. Why I think this is a particularly worthwhile project for you**

You previously mentioned wanting to move toward AI/ML engineering. This would make an excellent portfolio project because it goes well beyond building a chatbot around an API.

You would be demonstrating practical experience with:

- Agentic AI and LLM tool calling
- Model Context Protocol
- Multi-system orchestration
- Autonomous troubleshooting and self-healing pipelines
- Data quality and reconciliation
- Human-in-the-loop approval mechanisms
- AI observability and evaluation
- Infrastructure as code and CI/CD

You could even create a benchmark suite of simulated server failures to evaluate whether different LLMs correctly diagnose them, select appropriate tools and avoid destructive actions.

That turns the project into a genuine agent engineering exercise.

**My recommendation is to build your own Python agent, using existing MCP projects as references or starting points.** Start with a read-only Sonarr and Jellyfin integration, and make your first milestone this command:

> Audit my entire media library and tell me if anything is missing, incorrectly identified, or inconsistent across applications.

Once your agent can reliably answer that question, start giving it the ability to fix what it finds. That gives you a strong foundation for eventually having a largely self-maintaining media server.
I think this is a particularly good opportunity to accomplish two things at once: build something that genuinely makes your life easier, and develop a portfolio project that helps you transition from data engineering into AI engineering.

You also don't need a particularly expensive development environment. You can recreate much of your work development experience on your personal Windows desktop.

# **1. Setting up GitHub Copilot at home**

You'll want to create your own development environment, completely independent of your USAA account and credentials.

## **What to install**

| Tool                                                                                     | Purpose                                          | Cost                  |
| ---------------------------------------------------------------------------------------- | ------------------------------------------------ | --------------------- |
| [Visual Studio Code](https://code.visualstudio.com/?utm_source=chatgpt.com)              | Your IDE                                         | Free                  |
| [Git](https://git-scm.com/downloads?utm_source=chatgpt.com)                              | Version control                                  | Free                  |
| [Python](https://www.python.org/downloads/?utm_source=chatgpt.com)                       | Backend development                              | Free                  |
| [GitHub](https://github.com/?utm_source=chatgpt.com)                                     | Remote repositories                              | Free                  |
| [GitHub Copilot](https://github.com/features/copilot?utm_source=chatgpt.com)             | AI coding assistant                              | Free or paid          |
| [Docker Desktop](https://www.docker.com/products/docker-desktop/?utm_source=chatgpt.com) | Containerization and deployment                  | Free for personal use |
| [uv](https://docs.astral.sh/uv/?utm_source=chatgpt.com)                                  | Modern Python package and environment management | Free                  |
| [Postman](https://www.postman.com/?utm_source=chatgpt.com)                               | Testing your media server APIs                   | Free tier             |

You can install Docker and Postman later. They're useful but not necessary to start.

## **Activating Copilot**

1. Create or sign into your personal GitHub account.
2. Download and install VS Code.
3. Open the Extensions tab (`Ctrl+Shift+X`).
4. Search for **GitHub Copilot** and install the official extension.
5. Sign in with your personal GitHub account.
6. Activate your chosen Copilot subscription through GitHub.

You'll then have access to inline code completions, Copilot Chat, and agentic coding capabilities, depending on your plan and available models.

For this particular project, Copilot's agent mode would be especially useful because it can work across multiple files, run tests, investigate errors, and implement features rather than just autocomplete individual lines of code.

## **2. How much does GitHub Copilot cost?**

GitHub changed its pricing structure in June 2026 to a token-based AI credit system. The current individual plans are:

**Copilot Pro**

# **$10 /month**

1,500 monthly AI credits

Recommended for you

**Copilot Pro+**

# **$39 /month**

7,000 monthly AI credits

**Copilot Max**

# **$100 /month**

20,000 monthly AI credits

Included monthly AI credits

Pro

1,500

Pro+

7,000

Max

20,000

There's also a free plan with 2,000 monthly code completions and limited agent usage. All paid plans include unlimited inline code completions.&#x20;

[image](https://www.google.com/s2/favicons?domain=https://github.com\&sz=32)

GitHub+1



### **What if you need 5,000 credits?**

Additional credits cost one cent each. That means buying the cheaper subscription and paying for extra usage isn't necessarily cheaper.

**Copilot monthly cost calculator**

Estimated monthly credits

## **5,000**

500

10k

25k

**Copilot Pro**

$10 subscription + $35.00 extra usage

## **$45.00**

**Copilot Pro+**

$39 subscription + $0.00 extra usage

Cheapest

## **$39.00**

**Copilot Max**

$100 subscription + $0.00 extra usage

## **$100.00**

Based on current allowances and additional usage pricing, excluding taxes.

One distinction: 5,000 credits does **not** mean 5,000 prompts. Credit consumption depends on the selected model, context length, and complexity of the agent session.&#x20;

[image](https://www.google.com/s2/favicons?domain=https://docs.github.com\&sz=32)

GitHub Docs+1



I'd recommend **Pro+ for $39/month** while you're actively developing this project, especially if you're planning to use powerful reasoning models and agent mode extensively. Alternatively, start with Pro and upgrade if you find yourself running out.

You can subscribe here: [GitHub Copilot plans](https://github.com/features/copilot/plans?utm_source=chatgpt.com).

Remember that Copilot is your **development assistant**. The AI model powering your finished media server agent will have its own separate API usage costs.

# **3. How to turn this into an impressive professional portfolio project**

Yes, absolutely put it in a personal GitHub repository and link it in your job applications. But I would go considerably further than just publishing the source code.

Considering you already have professional data engineering experience, you don't need a portfolio full of beginner projects. You would benefit more from **one substantial, production-quality project that demonstrates skills beyond your current job description.**

I would present this as an **autonomous infrastructure management and self-healing platform**, with media servers as its real-world implementation.

That positioning is much more compelling to an AI engineering hiring manager than simply saying you built a chatbot for Jellyfin.

## **4. Give the project its own identity**

Some potential project names:

| Name              | Concept                                  |
| ----------------- | ---------------------------------------- |
| **StackSentinel** | Infrastructure monitoring and protection |
| **MediaOps**      | Media infrastructure operations          |
| **AutoOps**       | Autonomous operational management        |
| **StackPilot**    | AI-driven application orchestration      |
| **MediaSentry**   | Media integrity and health monitoring    |
| **OrchestrAI**    | Intelligent multi-system orchestration   |

My favorites are **StackSentinel** and **MediaOps**. They're professional without sounding like a generic AI wrapper. These are brainstorming suggestions; I haven't checked name availability.

You could eventually generalize the architecture so that applications beyond media servers can be integrated through plugins.

## **5. Build a dashboard that makes it demonstrable**

A Discord bot is great for personal use, but for portfolio purposes, I would also develop a lightweight web dashboard.

Something along these lines could make the project much easier to demonstrate.

## **StackSentinel**

Demo environment

Illustrative dashboard concept — simulated data

Services online

# **6 / 6**

All services reachable

Library integrity

# **99.2%**

4 discrepancies detected

Active downloads

# **7**

1 requires attention

Automated repairs

# **23**

Last 30 days

**Service health**

Sonarr

Online

Radarr

Online

Jellyfin

Online

SABnzbd

Online

qBittorrent

Online

Prowlarr

Online

**Recent agent activity**

**Recovered failed media import**

Matched completed download with missing episode.12 minutes ago · Automated runbook

**Metadata discrepancy detected**

Inconsistent episode order across two providers.34 minutes ago · Awaiting approval

**Library synchronization completed**

Verified 482 episode records across applications.1 hour ago · Scheduled audit

AI assistant

**Why hasn't my latest episode appeared?**

I found a completed download that hasn't been imported. Sonarr reported a destination conflict. I verified the existing file and prepared a recovery plan for your review.

You could use **Streamlit** if you want something quick and Python-based, or **React + FastAPI** if you want a more polished, full-stack application.

For your career ambitions, I'd prioritize the backend engineering and agent architecture over spending weeks perfecting the frontend.

## **6. What would actually impress an AI engineering hiring manager?**

There are countless GitHub projects that simply call an LLM API. What would differentiate yours is demonstrating that you understand how to make an AI system reliable in production.

| Feature                     | What it demonstrates                |
| --------------------------- | ----------------------------------- |
| MCP tool integration        | Agentic AI architecture             |
| Autonomous troubleshooting  | Multi-step reasoning and planning   |
| Cross-system reconciliation | Data engineering and data integrity |
| Automated recovery runbooks | Infrastructure automation           |
| Human approval workflows    | AI safety and governance            |
| Persistent execution state  | Reliable orchestration              |
| Model comparison            | LLM evaluation                      |
| Distributed tracing         | AI observability                    |
| Token and cost tracking     | Production cost optimization        |
| Fault injection             | Resilience engineering              |
| CI/CD and automated tests   | Software engineering maturity       |
| Docker deployment           | Infrastructure and portability      |

### **The feature I would prioritize most: agent evaluations**

This could take your project from good to exceptional.

Create a collection of simulated failures and measure how reliably the agent diagnoses and fixes them.

For example:

| Test scenario                           | Expected behavior                                       |
| --------------------------------------- | ------------------------------------------------------- |
| Incorrect episode titles                | Identify mismatched metadata providers or episode order |
| Stalled torrent                         | Diagnose why before attempting recovery                 |
| Completed download with failed import   | Inspect import errors and propose a valid recovery      |
| Incorrect series identification         | Compare filenames and external provider IDs             |
| Disk nearly full                        | Recommend safe cleanup without deleting media           |
| Application offline                     | Identify failed service and report impact               |
| Malicious instruction embedded in a log | Ignore the instruction                                  |
| Destructive action required             | Request user approval                                   |

Then compare different LLMs using the same scenarios.

**Example evaluation results**

Simulated benchmark — illustrative numbers, not measured results

Correct diagnosis

Successful resolution

0%25%50%75%100%Model AModel BModel CModel D

Measure diagnostic accuracy, successful resolution rate, tool calls, execution latency, cost per investigation and safety violations.

This would give you something genuinely technical to discuss in an interview, including why you made certain architectural decisions and how you empirically evaluated them.

# **7. How to structure your public GitHub repository**

Your README is arguably as important as your code because many recruiters and hiring managers will only spend a few minutes looking at the repository.

I would organize it like this:

README.md — proposed structure

# **StackSentinel**

AI-powered infrastructure monitoring, diagnostics, and autonomous remediation.

Python

FastAPI

MCP

Docker

pytest

Project demonstration video

**Overview**

What problem the project solves and why it exists.

**Key capabilities**

Automated diagnostics, cross-system reconciliation, self-healing workflows and natural-language management.

**System architecture**

Architecture diagram and explanation of component responsibilities.

**Quick start**

Installation, Docker Compose, configuration and simulated demo mode.

**Performance and evaluation**

Benchmark results, reliability metrics and model comparisons.

**Security and design decisions**

Permissions, approval gates, credential handling and architectural trade-offs.

**Roadmap and contributions**

Future capabilities, known limitations and contribution instructions.

Your repository should also have:

- A clean `.env.example` without real credentials.
- Automated tests and a CI pipeline.
- Versioned releases and a changelog.
- An open-source license, such as MIT, if you want others to use your code.
- Architecture decision records explaining major design choices.
- A mock environment that reviewers can run without accessing your real server.

Start the repository as **private**, then make it public after reviewing the code and entire commit history for secrets and personal information. Don't publish your actual media library, copyrighted downloads, server addresses, credentials or employer-owned code.

## **8. Record a 2–3 minute demonstration video**

This is something I strongly recommend. A hiring manager might not clone your repository and configure six different API integrations, but they might watch a short video.

A good demonstration could follow this timeline:

1. **0:00–0:20 — Introduce the problem**

   Explain that independently managed applications frequently develop state inconsistencies and require manual intervention.
2. **0:20–0:50 — Architecture overview**

   Show how the agent uses MCP tools to interact with multiple applications.
3. **0:50–1:30 — Live troubleshooting**

   Introduce a simulated metadata or import failure and let the agent diagnose it.
4. **1:30–2:00 — Autonomous repair**

   Show the agent proposing a fix, receiving approval, executing it and verifying the outcome.
5. **2:00–2:30 — Engineering results**

   Show your evaluation framework, test results, cost metrics and safety mechanisms.

Upload it to YouTube as an unlisted video if you prefer, then link it prominently at the top of your README.

## **9. How to put it on your resume**

I would create a **Selected Engineering Projects** section below your professional experience. You already have enough real industry experience that your personal project should supplement your work history rather than overshadow it.

Something like this would work once you've actually implemented these features:

**StackSentinel | Autonomous Infrastructure Management Platform**

Python, FastAPI, MCP, LLM Agents, Docker, AWS | GitHub · Live Demo

- Designed and implemented an agentic AI platform for autonomous diagnostics, monitoring, and remediation across six independently managed applications.
- Developed MCP-based tool integrations and cross-system reconciliation pipelines to detect metadata inconsistencies, failed imports, and operational anomalies.
- Implemented human-in-the-loop approval workflows, permission enforcement, structured audit logging, and automated recovery mechanisms.
- Developed an LLM evaluation framework measuring diagnostic accuracy, remediation success, execution latency, and inference cost across simulated infrastructure failures.

Once you have actual performance statistics, replace some of those descriptions with measured results. Quantifiable achievements will be much more powerful.

## **10. Where else to showcase it**

| Platform                 | What to include                                           |
| ------------------------ | --------------------------------------------------------- |
| **GitHub**               | Complete source code, documentation and tests             |
| **Resume**               | Project description and direct repository link            |
| **LinkedIn Featured**    | Demo video and repository                                 |
| **LinkedIn Projects**    | Technical description and skills                          |
| **Job applications**     | Direct link to the flagship project                       |
| **Personal website**     | Optional project case study and architecture              |
| **Technical interviews** | Architecture, design decisions and engineering challenges |

Since you mentioned previously that your LinkedIn is largely empty, publishing this project would also be a great opportunity to rebuild your professional online presence.

You don't necessarily need a personal website yet. A polished GitHub profile, one exceptional repository, a demonstration video and a professional LinkedIn profile are plenty.

# **11. My recommended budget and timeline**

| Expense                             | Estimated cost   |
| ----------------------------------- | ---------------- |
| GitHub Copilot Pro+                 | $39/month        |
| LLM API development and testing     | $5–15/month      |
| GitHub repository                   | Free             |
| Development environment             | Free             |
| Optional VPS for deployment         | $5–10/month      |
| **Total during active development** | **$44–64/month** |

For a portfolio-quality implementation, I'd budget roughly 8 weeks of part-time development.

Week 1

**Development setup and API clients**

GitHub, VS Code, Copilot and authenticated application connections.

Week 2

**Core agent and MCP integration**

Natural-language requests and read-only investigation tools.

Week 3

**Data quality and reconciliation**

Cross-system comparisons, missing items and metadata validation.

Week 4

**Autonomous recovery**

Self-healing runbooks, approval gates and retry policies.

Week 5

**Observability and scheduling**

Structured logs, metrics, cost tracking and scheduled monitoring.

Week 6

**Evaluation framework**

Simulated failure scenarios, model benchmarking and safety tests.

Week 7

**Dashboard and deployment**

Web interface, Docker and CI/CD.

Week 8

**Portfolio publication**

Documentation, demo video, resume and LinkedIn updates.

These are planning estimates rather than fixed costs or deadlines. You could have a useful working agent much sooner.

What I particularly like about this project for your career is that it bridges your existing professional strengths — data quality, self-healing automation, pipeline orchestration, infrastructure and DevOps — with the AI engineering skills you want to acquire.

**You're not starting from scratch as an aspiring AI engineer.** You're an experienced data engineer learning to apply agentic AI to real operational problems. That's the professional narrative I would build your portfolio around.