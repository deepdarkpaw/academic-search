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
| Venues | Target-journal registry (ISSN / aliases) via `configs/venues.yaml` |
| Full text | Ranked candidates with access class; no silent unauthorized sources |
| Download | Resumable `.tmp` transfers, PDF validation, conflict handling, skip-if-valid |
| Secrets | Config holds **refs only**; values live in the OS keyring |
| Transport | stdout = JSON-RPC only; logs and diagnostics on stderr |

### MCP tools (six)

1. **`search_papers`** — query, venues, authors, year range, OA filter, sources, sort, limit, cursor  
2. **`get_paper`** — resolve by exactly one of DOI / OpenAlex ID / IEEE ID / arXiv ID / internal ID  
3. **`list_venues`** — configured target venues and metadata  
4. **`find_fulltext`** — ranked full-text candidates for a minimal paper ref (`id`/`doi`) or a top-level DOI (does not download)  
5. **`download_pdf`** — download using a **server-issued** candidate; blocks until complete or failure  
6. **`service_status`** — provider enablement, missing credential **names**, non-secret diagnostics  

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

Other providers in the example (crossref, arxiv, hplpb, cambridge, and default-off experimental adapters) typically need no keyring entries. Experimental providers (`optica`, `sciengine`, `opticsjournal`) stay off unless you knowingly enable them.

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
