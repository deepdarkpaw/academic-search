# academic-search

A local **stdio MCP server** for journal-scoped paper search, lookup, full-text discovery, and PDF downloads. The executable includes **185 individual journals** and default API endpoints. It does not embed an LLM or browser.

**Normal use needs only the executable and your MCP client's configuration. No external YAML or journal file is required.** Go is needed only to build from source.

## Connect from an MCP client

### JSON configuration (Claude Desktop and similar clients)

```json
{
  "mcpServers": {
    "academic-search": {
      "command": "D:/tools/academic-search.exe",
      "env": {
        "OPENALEX_API_KEY": "YOUR_OPENALEX_API_KEY",
        "UNPAYWALL_EMAIL": "you@your-institution.edu",
        "ACADEMIC_SEARCH_DOWNLOAD_DIR": "D:/papers"
      }
    }
  }
}
```

Replace the example values and remove entries you do not use. On Linux/macOS, set `command` to the absolute path of the compiled `academic-search` binary. An entry containing only `command` starts with built-in defaults; individual sources may still require credentials.

### TOML configuration (Codex)

```toml
[mcp_servers.academic-search]
command = 'D:\tools\academic-search.exe'

[mcp_servers.academic-search.env]
OPENALEX_API_KEY = "YOUR_OPENALEX_API_KEY"
UNPAYWALL_EMAIL = "you@your-institution.edu"
ACADEMIC_SEARCH_DOWNLOAD_DIR = 'D:\papers'
```

The client passes these environment variables to the server process. No `--config` argument is needed.

## Environment variables

| Variable | Purpose |
|---|---|
| `OPENALEX_API_KEY` | OpenAlex API key |
| `IEEE_API_KEY` | IEEE Xplore API key; enables the source |
| `WOS_API_KEY` | Web of Science Starter API key; enables the source |
| `SPRINGER_API_KEY` | Springer Nature API key; enables the source |
| `SCIENCEDIRECT_API_KEY` | Elsevier API key; enables the source |
| `SCIENCEDIRECT_INSTITUTION_TOKEN` | Optional Elsevier institution token, separate from the API key |
| `UNPAYWALL_EMAIL` | Real contact email for Unpaywall; enables the source |
| `CROSSREF_EMAIL` | Contact email for Crossref |
| `ACADEMIC_SEARCH_DATA_DIR` | Application data directory |
| `ACADEMIC_SEARCH_DOWNLOAD_DIR` | PDF output directory |
| `ACADEMIC_SEARCH_DOWNLOAD_DOH_URL` | Optional HTTPS DNS-JSON endpoint for PDF hosts resolved to Fake-IP; normally leave unset |
| `ACADEMIC_SEARCH_DATABASE_PATH` | Optional explicit SQLite path |
| `ACADEMIC_SEARCH_VENUES_FILE` | Optional custom journal YAML, replacing the embedded catalog |

Each provider also accepts `<PROVIDER>_ENABLED`, such as `ARXIV_ENABLED=false`, `OPTICA_ENABLED=true`, or `IEEE_ENABLED=false`. Names are uppercase versions of provider IDs. An explicit environment enable/disable setting takes precedence over automatic activation by an API key.

Existing authentication mechanisms can receive `<PROVIDER>_TOKEN`, `<PROVIDER>_COOKIE`, and `<PROVIDER>_COOKIE_HOST` instead of keyring references. These only supply credentials to the existing adapters; they do not add new publisher login or subscription flows.

Empty environment values are treated as unset. Non-empty environment credentials take precedence over configured keyring references and remain in memory; they are not copied to YAML, SQLite, logs, or MCP responses.

### Default locations

The application data directory does not depend on where the client launches the process:

- Windows: `%APPDATA%\academic-search`
- macOS: `~/Library/Application Support/academic-search`
- Linux: `$XDG_CONFIG_HOME/academic-search`, or `~/.config/academic-search`

Unless explicitly overridden:

- Database: `<data directory>/academic-search.db`
- Downloads: `<data directory>/downloads`
- Journal catalog: embedded in the executable

Changing `ACADEMIC_SEARCH_DATA_DIR` also moves the default database and download locations. Existing files are not automatically migrated; point the directory variables at your existing locations if you want to continue using them.

## Optional advanced YAML

Precedence is **built-in defaults → explicit YAML → non-empty environment variables**.

Use YAML only when you need settings such as custom endpoints, timeouts, cache size, or keyring references:

```text
academic-search.exe --config D:/settings/academic-search.yaml
```

A partial file is sufficient; omitted provider fields retain their defaults:

```yaml
cache:
  ttl: 12h
providers:
  crossref:
    timeout: 20s
  optica:
    enabled: true
```

`configs/config.example.yaml` documents all settings. No file is automatically loaded from the current working directory. A non-empty `paths.venues` selects a custom catalog; leaving it empty uses the embedded catalog.

With `--config`, explicit relative paths are resolved relative to that YAML file, including relative environment overrides. Without YAML, relative path overrides are anchored in the application data directory; a relative data directory is anchored under the default user application directory. Absolute paths are recommended when sharing settings across clients.

### Optional keyring configuration

Keyring remains available as an alternative to environment credentials:

```yaml
providers:
  ieee:
    enabled: true
    credential_ref: ieee_api_key
```

```text
academic-search-credential.exe --config D:/settings/academic-search.yaml set ieee_api_key
academic-search-credential.exe --config D:/settings/academic-search.yaml status ieee_api_key
academic-search-credential.exe --config D:/settings/academic-search.yaml delete ieee_api_key
```

`set` prompts for a secret without echoing it, or reads it from stdin. The keyring service name is `server.name` (default `academic-search`); the reference is its account name. The credential helper executable is not required when using environment variables.

ScienceDirect sends `SCIENCEDIRECT_API_KEY` as `X-ELS-APIKey`. Its optional institution token is sent as `X-ELS-Insttoken`. These are distinct from university web SSO credentials and browser cookies.

## MCP tools

1. **`search_papers`** — search configured sources with journal, author, and year filters.
2. **`get_paper`** — resolve a DOI, OpenAlex ID, IEEE ID, arXiv ID, or internal ID.
3. **`list_venues`** — look up a journal by title, alias, ID, or ISSN, or list the whole catalog.
4. **`find_fulltext`** — discover full-text candidates for a paper reference or DOI.
5. **`download_pdf`** — download a server-issued PDF candidate.
6. **`service_status`** — show enabled sources and missing credential names.
7. **`research_start`** — start a persistent multi-page search.
8. **`research_continue`** — continue that search.
9. **`research_status`** — inspect its source coverage.
10. **`research_results`** — page through its saved, deduplicated results.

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

- Crossref/OpenAlex search selected journals by ISSN. Optical Engineering, 光学精密工程, and 应用光学 currently use these index APIs, not native SPIE/EOPE/YYGX search adapters.
- Optica searches each matching journal once across its ISSN variants. IEEE, ScienceDirect, and Springer query their own journals with independent ISSN requests; Web of Science queries across publishers.
- Persistent searches keep each task's journal scope across restarts and support journal/year-only searches without a keyword.
- `OE` means **Optics Express**; use `Optical Engineering` or `Opt. Eng.` for the SPIE journal. `Applied Optics` and `应用光学` are distinct journals.
- Journal registration does not by itself provide publisher full-text access. Optica/SciEngine remain default-off experimental sources; the OpticsJournal parser is not wired as a native search provider.

Journal definitions are maintained in `configs/venues.yaml` and embedded at build time. Rebuild to update the built-in catalog, or explicitly select a custom file.

`search_papers` fuses provider ranks and keeps overflow for subsequent pages. Pass `next_cursor` as `cursor` with the same filters, sort and limit. Quick-search cursors are process-local and expire after four minutes; expired or pre-v5 cursors require a fresh search. For durable scans, start a new `research-v3` run rather than reusing a pre-v3 run. `open_access_only` uses source-provided access evidence; it does not mean a downloadable PDF exists. Crossref only includes records with recognized OA license evidence when this filter is set; other copies can still be found through OpenAlex or Unpaywall.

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

## Build and verify

Go **1.25+** is required to build:

```bash
go build -o release/v0.4.0/academic-search.exe ./cmd/academic-search
go build -o release/v0.4.0/academic-search-credential.exe ./cmd/academic-search-credential
go test ./...
go vet ./...
```

For Linux/macOS, omit `.exe` from output filenames. Distribute just the main binary for normal client-environment setup; do not copy the repository or `configs` directory alongside it.

The process speaks MCP on stdout and writes logs only to stderr. Launch it through the MCP client; running it in a terminal waits for protocol messages.

## Troubleshooting

- Source missing: inspect `service_status`, configure its API key/email, and check any explicit `*_ENABLED` override.
- `anonymous_search_paused`: OpenAlex is temporarily blocking anonymous searches under load. Retry later or supply `OPENALEX_API_KEY`. Other successful sources still return results.
- Custom path not found: check the absolute path or its documented YAML/data-directory base.
- Default journal missing: use `list_venues`; make sure you are running the rebuilt executable rather than an older copy.
- Optional keyring unavailable: use the corresponding environment credential instead.
- `synthetic_dns`: a local DNS/proxy mode returned `198.18.x.x` or `198.19.x.x` for a PDF host. Configure the proxy's DNS to return real addresses for these hosts, or set `ACADEMIC_SEARCH_DOWNLOAD_DOH_URL=https://dns.google/resolve` in the MCP client's `env` and restart. This optional DNS-JSON lookup sends only the hostname to the chosen resolver and still rejects non-public targets. It requires routes to the actual public addresses.
- `browser_verification_required`, `upstream_rejected`, or `auth_required`: the publisher did not serve a PDF to this request. Run `find_fulltext` with `verify: true` to check other recorded locations. Some articles may only be available from the publisher in a browser or through institutional access.
- Check the MCP `initialize` response (`serverInfo.version`) if the tool shape looks outdated. Point the client at the new `release/v0.4.0` executable and restart its MCP session.
