# academic-search

Local Go MCP server for scholarly search, venue filtering, full-text discovery, and reliable PDF download. It speaks MCP over **stdio** for clients such as Codex and Claude Desktop. The server does not embed an LLM or a browser; the host AI orchestrates tools while this process provides deterministic, legal-source access.

## Prerequisites

- **Go 1.25+**
- Legal-source policy: only official APIs, publisher pages, and authorized open-access or user-licensed endpoints. Sci-Hub and similar unauthorized mirrors are not supported and will never be used as a download fallback.
- Optional: OS keyring support for provider API keys, refresh tokens, and subscription cookies

## Capabilities

| Area | Behavior |
|------|----------|
| Search | Parallel provider search with DOI normalization and de-duplication |
| Research | Durable multi-page runs with per-source coverage states |
| Venues | Target-journal registry (ISSN / aliases) via `configs/venues.yaml` |
| Full text | Ranked candidates with access class; no silent unauthorized sources |
| Download | Resumable `.tmp` transfers, PDF validation, conflict handling, skip-if-valid |
| Secrets | Config holds **refs only**; values live in the OS keyring |
| Transport | stdout = JSON-RPC only; logs and diagnostics on stderr |

### MCP tools

1. **`search_papers`** — one-page preview across configured providers  
2. **`get_paper`** — resolve by exactly one of DOI / OpenAlex ID / IEEE ID / arXiv ID / internal ID  
3. **`list_venues`** — configured target venues and metadata  
4. **`find_fulltext`** — ranked full-text candidates for a minimal paper ref (`id`/`doi`) or a top-level DOI (does not download)  
5. **`download_pdf`** — download using a **server-issued** PDF candidate; blocks until complete or failure  
6. **`service_status`** — provider enablement, missing credential **names**, non-secret diagnostics  
7. **`research_start`** — create a durable research run and execute one bounded step  
8. **`research_continue`** — advance that run without changing the query  
9. **`research_status`** — read coverage without spending quota  
10. **`research_results`** — page unique works saved for the run  

Optional credentialed sources: IEEE, Web of Science Starter, Springer Nature Meta, ScienceDirect. Use the project skill `.pi/skills/academic-research` for survey workflows.

### Search individual journals

Use **`list_venues`** with `{"query":"Physical Review"}` to find related titles. An exact name, alias, ID or ISSN such as `PRL` or `00319007` returns just that journal; otherwise the lookup matches a case-insensitive substring. `{}` lists the full catalog.

**`search_papers` and `research_start`** accept a mix of exact titles, aliases, catalog IDs and print/electronic/historical ISSNs in `venues`. The catalog contains 185 journals. No discipline selection is required. Each selected title expands to its own ISSNs; specifying the same journal twice does not duplicate its requests. Omit `venues` to search beyond the catalog.

```json
{"query":"metasurface","venues":["Nature Photonics","JACS","PRL","IEEE TAP","Adv. Mater."],"limit":10}
```

Also available: `BOE` (Biomedical Optics Express), `OME` (Optical Materials Express), `JLT` (Journal of Lightwave Technology), `Angew. Chem. Int. Ed.`, `PRB`, `PIER B`, `IEEE TMTT`, `ACS Nano`, `AFM`, 中国光学, 发光学报, 化学学报, 化工学报, 物理学报, 电子学报, 通信学报, 材料工程, and 复合材料学报. Similar names refer to separate journals: `BOE` is not `OE`, and `化学学报` is not `化工学报`.

`list_venues` reports optional **journal-level** `indexes` tags. The built-in snapshot matches ISSNs against:

- `scie` (often called SCI): 155 journals with the explicit SCIE designation in the Web of Science column of [JCR 2025 via ShowJCR](https://github.com/hitfyd/ShowJCR/tree/4687a8f608f20aaf004299992f5d347dba009361), released 2026-06-17. ESCI alone does not qualify. Verify current status in [Clarivate's Master Journal List](https://mjl.clarivate.com/).
- `ei`: 164 journals in the [Elsevier Ei Compendex source list](https://www.elsevier.com/products/engineering-village/databases/compendex) dated 2026-08-07, `SERIALS` sheet, source type `Journal` only. IEEE is a publisher, not an EI designation.

The counts overlap. Missing tags mean unconfirmed coverage. Tags do not restrict searches, prove that an individual paper or year is indexed, or provide live database access. Use actual provider IDs such as `crossref` and `openalex` in `sources`, not `sci` or `ei`.

Another example:

```json
{
  "query": "fiber laser",
  "venues": ["JOSA B", "Optics & Laser Technology", "Optical Engineering"],
  "sources": ["crossref", "openalex"],
  "limit": 25
}
```

- Crossref/OpenAlex search the selected journals by ISSN. Optical Engineering, 光学精密工程, and 应用光学 currently use these index APIs, not native SPIE/EOPE/YYGX search adapters.
- When enabled, Optica searches each matching journal once across its ISSN variants; IEEE, ScienceDirect, and Springer use independent single-ISSN requests for their own journals. Web of Science uses independent ISSN requests across publishers. Selecting multiple journals no longer sends just the first ISSN to those adapters.
- Durable searches persist each job's journal scope, including across process restarts, and support journal/year-only searches without a keyword.
- `OE` retains its existing meaning, **Optics Express**; use `Optical Engineering` or `Opt. Eng.` for the SPIE journal. `Applied Optics` and `应用光学` are distinct journals.
- Journal registration enables targeted search; it does not by itself add publisher full-text access.

Search cursors now use v5 and research plans use research-v3. Start a fresh search/run after upgrading from the earlier journal routing.

### Cryogenics and low-temperature literature

Both `search_papers` and `research_start` accept `group:cryogenics` as a journal filter. It selects 12 journals, not a topic expansion; use `Cryogenics` for just the Elsevier journal. You can also filter by a checksum-valid ISSN outside the catalog (up to 100 distinct ISSNs per query). General indexes use that exact ISSN; unknown titles are not guessed.

```json
{"query":"cryocooler","venues":["group:cryogenics"],"from_year":2020,"limit":10}
```

- International titles: Cryogenics, Journal of Low Temperature Physics (`JLTP`), Low Temperature Physics, Superconductor Science and Technology (`SUST`), IEEE Transactions on Applied Superconductivity, and International Journal of Refrigeration (`IJR`).
- Japan: 低温工学 (`TEION KOGAKU`) and 日本冷凍空調学会論文集. The [J-STAGE WebAPI](https://www.jstage.jst.go.jp/static/pages/JstageServices/TAB3/-char/en) accepts Japanese and English terms such as `冷凍機` or `cryocooler`. Its article results do not identify OA status; automatic routing skips it for OA-only searches. Powered by [J-STAGE](https://www.jstage.jst.go.jp/) (JST). Review its terms before use; commercial use requires permission.
- China: 制冷学报 (`Journal of Refrigeration`) adds [DOAJ](https://doaj.org/api/v4/docs). Recent records may use English titles only. For articles without a DOI, pass `doaj:<id>` to `get_paper.internal_id`. DOAJ exposes up to 1,000 results per query; narrow the dates or use a research run with both years set to partition by year.
- 低温工程, 低温物理学报, and 低温与超导 are indexed only where available. Their catalog entries do not imply native access to CNKI or Wanfang. Check `coverage_notes` and the provided journal links before interpreting an empty result.

These public indexes need no key. They participate automatically for matching catalog titles. To search them beyond the catalog, specify `sources` explicitly, e.g. `["doaj", "jstage"]`. Set `DOAJ_ENABLED=false` or `JSTAGE_ENABLED=false` to disable them. For systematic searches, supply multilingual `query_variants` to `research_start` and check `research_status.coverage`; counts from different sources overlap and cannot be added as a unique article count.

### Paper output and downloads

Paper responses contain canonical identifiers, title, display-name authors, optional abstract/year/journal/citation count, source names, and full-text candidates. Internal provenance and raw provider records are not exposed.

1. Call `find_fulltext`, e.g. `{"doi":"10.1364/oe.22.006535"}`. It includes repository copies and distinguishes the published version, accepted manuscript, and preprint. Article landing pages are not PDF candidates.
2. Pass the returned `work_id` to `download_pdf`, e.g. `{"work_id":"doi:10.1364/oe.22.006535"}`. To choose a specific version, include the exact issued `candidate`; arbitrary URLs are not accepted. Candidates expire after 30 minutes and are not carried across restarts.
3. If the top link fails, rerun `find_fulltext` with `"verify":true`. It performs bounded anonymous checks, prioritizes a candidate with `pdf_verified: true`, and reports blocked or failed attempts. That flag means the response had a PDF header, not that the complete file has been validated or is openly licensed.

When the indexes have no candidate, `find_fulltext` can resolve a DOI through `doi.org` and check the publisher's article-level PDF link. An HTML page must confirm the requested DOI. Index misses remain visible in `failures` even if a separate source succeeds. `pdf_verified` only describes an anonymous PDF response header; inspect `download_pdf` for a completed file.

Transfers check PDF magic, EOF, declared length and reader-compatible structure before finalizing. Reuse checks the recorded file identity. Temporary files are isolated by work, URL and filename. After an interruption, call `find_fulltext` again if the server restarted, then use the same work ID, source URL and filename. Resume requires a strong ETag and a matching range; a changed remote file starts over. For large or slow PDFs, allow enough time in the MCP client; the server transfer budget is `download.timeout` (20 minutes by default). The service does not solve challenges or bypass publisher access controls.

### Public paper shape

`search_papers` and `get_paper` return a **compact** paper object for clients:

- `doi` when known; `id` only when DOI is absent  
- `title`, full display-name `authors` (`[]string`), optional abstract / year / venue_id / citation_count  
- filtered `external_ids`, deduped provider `sources`, optional `fulltext_candidates`  
- **not** exposed: provider records, field provenance, author given/family/ORCID, original IDs, source URLs  

Internal merge/provenance still run server-side; they are intentionally omitted from MCP output.

### Required download workflow

1. Call `search_papers` and/or `get_paper` and/or `find_fulltext`.  
2. Pass the **exact** `candidate` object returned by the server into `download_pdf`.  
3. `work_id` may be the internal id (`doi:…`) or a raw/URL DOI; valid DOIs are normalized to `doi:<normalized>` before lookup.  
4. **Do not fabricate candidates.** Hand-built or altered candidates are rejected.

## Build

From the module root:

```bash
go build -o academic-search ./cmd/academic-search
go build -o academic-search-credential ./cmd/academic-search-credential
```

Windows example:

```bash
go build -o academic-search.exe ./cmd/academic-search
go build -o academic-search-credential.exe ./cmd/academic-search-credential
```

## Configuration

1. Copy the example config and edit paths / providers:

   ```bash
   cp configs/config.example.yaml configs/config.yaml
   ```

2. Keep venue data at `configs/venues.yaml` (or point `paths.venues` at your copy).

3. Set a real Unpaywall contact email under `providers.unpaywall.email` (placeholder `@example.com` addresses keep Unpaywall disabled).

4. Secrets are **not** placed in YAML. Use reference fields only, for example:

| Provider | Config field | Example ref | Purpose |
|----------|--------------|-------------|---------|
| openalex | `credential_ref` | `openalex_api_key` | Optional API key |
| ieee | `credential_ref` | `ieee_api_key` | API key (required when IEEE is enabled) |
| ieee | `refresh_token_ref` | `ieee_refresh_token` | Optional refresh token |
| ieee | `cookie_ref` | `ieee_subscription_cookie` | Optional licensed-session cookie |
| ieee | `cookie_host` | `ieeexplore.ieee.org` | Host scope for cookie injection |
| wos | `credential_ref` | `wos_api_key` | Web of Science Starter API key |
| springer | `credential_ref` | `springer_api_key` | Springer Nature API key |
| sciencedirect | `credential_ref` | `sciencedirect_api_key` | Elsevier API key; sent as `X-ELS-APIKey` |
| sciencedirect | `institution_token_ref` | `sciencedirect_insttoken` | Optional Elsevier institution token for entitled content |

Other providers in the example (crossref, arxiv, hplpb, cambridge, and default-off experimental adapters) typically need no keyring entries. Experimental providers (`optica`, `sciengine`, `opticsjournal`) stay off unless you knowingly enable them.

### ScienceDirect API setup

The Elsevier Developer Portal's interactive page is a test client; its example key is not a production credential. Put your own API key in the keyring, enable the provider, and keep `base_url: https://api.elsevier.com`:

```yaml
providers:
  sciencedirect:
    enabled: true
    base_url: https://api.elsevier.com
    credential_ref: sciencedirect_api_key
    # Optional: needed only when Elsevier supplies an institution token.
    institution_token_ref: sciencedirect_insttoken
```

```bash
./academic-search-credential --config /absolute/path/to/config.yaml set sciencedirect_api_key
./academic-search-credential --config /absolute/path/to/config.yaml status sciencedirect_api_key
```

The adapter sends the key as `X-ELS-APIKey` for ScienceDirect Search v2 and does not put it in the URL. An institution token is separate from the API key: metadata search works with the API key alone when Elsevier authorizes that application; entitled full-text retrieval may additionally require `X-ELS-Insttoken` and institution network/API authorization. A university web SSO or browser cookie is not used as an API key.

Keyring **service name** is `server.name` from config (default `academic-search`). The ref string is the keyring account name.

## Credential CLI

Binary: `academic-search-credential`

```text
academic-search-credential [--config PATH] set REF
academic-search-credential [--config PATH] delete REF
academic-search-credential [--config PATH] status REF
```

- Default `--config` is empty (same as the server): load built-in defaults, or pass the same YAML path the server uses.
- `set` reads the secret from a **hidden terminal prompt** when stdin is a TTY; otherwise from **stdin** (max 1 MiB). Only trailing CR/LF are stripped. Empty values are rejected. Secrets are never printed.
- `status` prints `exists` or `missing` on stdout.
- `delete` removes the ref (missing refs succeed). Progress messages go to stderr.

### Interactive (hidden) entry

```bash
./academic-search-credential --config /absolute/path/to/config.yaml set openalex_api_key
# type the key when prompted; input is not echoed
./academic-search-credential --config /absolute/path/to/config.yaml status openalex_api_key
```

### Piped input (password manager)

```bash
# Example: 1Password CLI
op read "op://Private/OpenAlex/credential" | ./academic-search-credential --config /absolute/path/to/config.yaml set openalex_api_key

# Example: plain pipe (avoid shell history for secrets)
printf '%s' "$IEEE_API_KEY" | ./academic-search-credential --config /absolute/path/to/config.yaml set ieee_api_key
```

Windows (PowerShell) pipe example:

```powershell
op read "op://Private/OpenAlex/credential" | .\academic-search-credential.exe --config "D:\path\to\config.yaml" set openalex_api_key
```

## Run the MCP server

```bash
./academic-search --config /absolute/path/to/config.yaml
```

- **stdout**: MCP JSON-RPC only  
- **stderr**: logs and human diagnostics  
- Do not redirect secrets into the server process environment if you can use the keyring CLI instead.

## Client configuration

Use the **compiled executable** and an **absolute** `--config` path. Never put API keys or cookies in client JSON.

### Codex (`config.toml` style)

```toml
[mcp_servers.academic-search]
command = "/absolute/path/to/academic-search"
args = ["--config", "/absolute/path/to/config.yaml"]
```

Windows:

```toml
[mcp_servers.academic-search]
command = "D:\\path\\to\\academic-search.exe"
args = ["--config", "D:\\path\\to\\config.yaml"]
```

### Claude Desktop (`claude_desktop_config.json`)

```json
{
  "mcpServers": {
    "academic-search": {
      "command": "/absolute/path/to/academic-search",
      "args": ["--config", "/absolute/path/to/config.yaml"]
    }
  }
}
```

Windows (escape backslashes in JSON):

```json
{
  "mcpServers": {
    "academic-search": {
      "command": "D:\\path\\to\\academic-search.exe",
      "args": ["--config", "D:\\path\\to\\config.yaml"]
    }
  }
}
```

## Security and legal limits

- Config and SQLite store **references and metadata only**, not raw API keys or cookies.
- Downloads stay under `paths.download_root`; paths are constrained to that root.
- Download URLs resolving to loopback, private, link-local, or metadata-service addresses are rejected; credentialed redirects cannot change host.
- Download candidates are short-lived service-issued values. After a server restart or candidate expiry, call `find_fulltext` again.
- MCP paper output is intentionally compact: internal provenance and provider-record details stay server-side and are not returned to clients.
- Access policy prefers official open access and explicitly authorized credentials; unknown rights are not labeled as open.
- Rate limits follow `providers.*.requests_per_second`.
- CAPTCHA / WAF / paywall failures surface as structured errors—not alternate pirate sources.
- You are responsible for complying with publisher terms and your institutional licenses.

## Troubleshooting

| Symptom | What to check |
|---------|----------------|
| Server exits on start | Config validation (`server.name`, paths, positive cache/download limits, enabled provider base URL / timeout / rate) |
| `unpaywall` disabled | Replace `email` placeholder with a real contact address |
| `ieee` disabled / missing credentials | Enable provider, set `credential_ref`, run credential CLI `set` / `status` |
| Keyring errors on a headless host | OS secret service may be unavailable; `service_status` reports missing credential **names** without values |
| `download_pdf` rejects candidate | Use the exact candidate from `find_fulltext` / search flow; after restart or expiry, run discovery again |
| Client sees log noise on the MCP stream | Ensure the client uses stdio correctly; logs belong on stderr |
| Venue filter misses a journal | Confirm ISSN/aliases in `configs/venues.yaml` and `paths.venues` |

Inspect non-secret health with the **`service_status`** tool after the server is connected.
