# forgejo-pages

A minimal, zero-config **Pages server for Forgejo** — the GitHub Pages
equivalent that Forgejo doesn't ship. Drop a `pages/` directory into any repo
and it's served instantly. No per-repo config, no sync step, no database.

```
https://pages.example.com/<owner>/<repo>/...
```

## How it works

`forgejo-pages` reads static files **directly from the bare git repos on disk**
(the same storage Forgejo uses). It resolves the repo's default branch and
serves the `pages/` directory from it via `git show`. Because it reads the
live git objects, there's nothing to deploy — push to the repo and the page
updates immediately.

## URL scheme (mirrors GitHub Pages project pages)

| URL | Serves |
|-----|--------|
| `/owner/repo/` | `pages/index.html` |
| `/owner/repo/foo.html` | `pages/foo.html` |
| `/owner/repo/sub/` | `pages/sub/index.html` |
| `/owner/repo/sub` | `pages/sub/index.html` (bare dir → index) |
| `/owner/` | `pages/index.html` from the `<owner>.forgejo` repo (user/org page) |

## Zero config

Just create a `pages/` directory in a repo's default branch:

```bash
mkdir pages
echo "<h1>Hello</h1>" > pages/index.html
git add pages && git commit -m "add pages" && git push
```

It's live at `https://pages.example.com/<owner>/<repo>/`.

## Configuration

Everything is configurable via **environment variables** or a **config file**
(`--config path`). Env vars take precedence over the config file.

| Env var | Config key | Default | Description |
|---------|-----------|---------|-------------|
| `FORGEJO_PAGES_REPO_ROOT` | `repo_root` | `/var/lib/forgejo/data/forgejo-repositories` | Where Forgejo stores bare repos (`<root>/<owner>/<repo>.git`) |
| `FORGEJO_PAGES_DIR` | `pages_dir` | `pages` | The directory inside each repo that is served |
| `FORGEJO_PAGES_LISTEN` | `listen` | `127.0.0.1:8088` | Bind address/port |
| `FORGEJO_PAGES_CACHE_TTL` | `cache_ttl` | `30s` | How long to cache a resolved file (0 disables) |
| `FORGEJO_PAGES_USER_REPO_SUFFIX` | `user_repo_suffix` | `.forgejo` | Repo name suffix for user/org pages (`<owner>.forgejo`) |
| `FORGEJO_PAGES_CONFIG` | — | — | Path to a config file (also via `--config`) |

### Config file (TOML)

```toml
repo_root = "/var/lib/forgejo/data/forgejo-repositories"
pages_dir = "pages"
listen = "127.0.0.1:8088"
cache_ttl = "30s"
user_repo_suffix = ".forgejo"
```

## Install

```bash
go build -o forgejo-pages .
```

Run as the same user that owns the repos (e.g. `git` on a Forgejo install):

```bash
sudo -u git ./forgejo-pages
```

### systemd

```ini
[Unit]
Description=Forgejo Pages server
After=network.target

[Service]
Type=simple
User=git
Group=git
Environment=FORGEJO_PAGES_REPO_ROOT=/var/lib/forgejo/data/forgejo-repositories
Environment=FORGEJO_PAGES_LISTEN=127.0.0.1:8088
ExecStart=/usr/local/bin/forgejo-pages
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
```

## Reverse proxy (Caddy)

```caddy
pages.example.com {
    reverse_proxy 127.0.0.1:8088
}
```

## Security

- **Path traversal is blocked** — `..` segments are rejected.
- **Only the `pages/` dir is exposed** — the server never serves arbitrary repo
  content, only the configured `pages_dir`.
- **Read-only** — it only runs `git show`; it never writes to the repos.
- **Bind to loopback** by default — put a reverse proxy in front for TLS.

## License

BSD 3-Clause
