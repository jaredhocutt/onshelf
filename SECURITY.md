# Security Policy

## Reporting a vulnerability

Please report security issues privately. Do not open a public GitHub issue, pull request, or discussion for a suspected vulnerability.

- Use GitHub private vulnerability reporting: open the repository's **Security** tab and choose **Report a vulnerability** (security advisory).
- Include the affected version or commit, steps to reproduce, and the impact you expect.

We aim to acknowledge reports within a few days and will coordinate a fix and disclosure timeline with you.

## Supported versions

Only the latest release of OnShelf receives security fixes. Run the most recent release, or `main` if you build from source.

## Trust boundaries

OnShelf is a self-hosted, single-binary application. Its security depends on how it is deployed:

- **HTTPS reverse proxy.** Run OnShelf behind an HTTPS reverse proxy and set `ONSHELF_COOKIE_SECURE=1`. Session cookies are HTTP-only, but without this flag they are not marked `Secure`. Leave `ONSHELF_COOKIE_SECURE` off for plain HTTP. When it is on, the proxy must overwrite any client-supplied `X-Forwarded-Proto` with the actual scheme, and the OnShelf backend must not be reachable by untrusted clients, because OnShelf does not verify that a forwarded header came from a proxy. Trusted `X-Forwarded-Proto: https` then makes OnShelf send `Strict-Transport-Security: max-age=31536000` (no `includeSubDomains` or `preload`). Direct TLS requests always receive HSTS. Plain HTTP never does.
- **Data directory and master key.** The data directory (`ONSHELF_DATA_DIR`) holds the SQLite database and cover cache. Newly created data directories are `0700`; existing directories are not chmodded, so check them yourself. Stored Audiobookshelf tokens and AI provider API keys are encrypted at rest with AES-256-GCM using separate, domain-separated keys derived from a single externally provisioned 32-byte master key. `onshelf serve` requires exactly one of `ONSHELF_MASTER_KEY_FILE` (path to exactly 32 raw bytes, located outside `ONSHELF_DATA_DIR`) or `ONSHELF_MASTER_KEY_BASE64` (standard Base64 decoding to exactly 32 bytes). Startup fails loudly—without logging raw or encoded key material—if neither source is set, both are set, or the configured source is missing, unreadable, malformed, wrong length, or inside the data directory. OnShelf never creates key files in `ONSHELF_DATA_DIR` and has no `/data/*.key` fallback. A valid 32-byte master key that does not match existing ciphertext passes startup and fails at runtime when those credentials are decrypted. Offline CLI subcommands (`healthcheck`, `version`, `backup`, `check`, `import`, `export`, `user`) do not require the master key. Keep database backups and master-key backups separate so a leaked database snapshot cannot decrypt stored credentials.
- **Master-key cutover and rollback.** Legacy `/data/*.key` files are not read and old ciphertexts are not migrated. After cutover, perform a one-time re-save of the user's Audiobookshelf token and the admin LLM, embeddings, and reranker API keys in Settings. A failed initial rollout before re-saving can revert to the previous image/unit and unchanged data; after re-saving, the old release cannot decrypt newly sealed credentials. Keep pre-cutover recovery material (pre-upgrade database backup and any legacy `*.key` files) protected and separate from the active data directory.
- **Admin-configured endpoints.** LLM URLs are set by an administrator and are treated as trusted. Audiobookshelf URLs are entered per account, so they are trusted as configured by that account holder. OnShelf does not defend against a malicious endpoint a trusted operator chose to configure.
- **Server timeouts.** The server bounds `ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout` (set above the 90s LLM client timeout, about 120s) and `IdleTimeout`. Long-running import, export, sync, backfill and MCP routes get extended per-request deadlines. Keep it behind a proxy that also enforces request limits.
- **Import and search bounds.** Uploads are size-limited and oversized ones are rejected with `413`. Concurrent imports are capped and excess requests get `429`. Row, ISBN and runs-per-row counts are capped. Search `q` is truncated to 256 characters and 16 terms. More than 20 `genre` filters or more than 20 `tag` filters returns `400`. Ratings reject NaN and Infinity values.
- **Formula-safe CSV export.** Exported CSV cells that start with spreadsheet formula characters are neutralised, so opening an export in a spreadsheet does not execute injected formulas. Re-importing an export remains lossless.

Accounts are local bcrypt passwords, optional OIDC SSO, or SHA-256-hashed API keys. Protect API keys and passwords as you would any other credential.
