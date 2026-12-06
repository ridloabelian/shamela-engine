# shamela-engine

**Headless Cross-Platform Al-Maktaba al-Shamela Search Engine, CLI, REST API & MCP Server.**

`shamela-engine` lets you run full-text Arabic search over curated classical Islamic packs—or the entire **8,589-book** Al-Maktaba al-Shamela v4 corpus + **6,236 Quran verses**—natively on **Linux, macOS, and low-RAM VPS instances (2–4 GB RAM)** from a single **13.8 MB** static Go binary (`CGO_ENABLED=0`, pure-Go SQLite FTS5 via `modernc.org/sqlite`), without requiring Windows Shamela desktop or Java.

---

## Core Architecture

- **Pure-Go SQLite FTS5 (`internal/store`)**: Zero-CGO `modernc.org/sqlite` engine supporting both the rich native relational+FTS5 schema (`pages_fts`, `quran_fts`, `books`, `authors`, `categories`, `toc`) and direct drop-in compatibility with pre-built `Maktabati/shamela-bm25` SQLite databases (`chunks` FTS5 table).
- **Arabic Search & Morphology Layer (`internal/arabic`)**:
  - Symmetric diacritic/tatweel stripping + hamza (`أإآٱ -> ا`), ta marbutah (`ة -> ه`), and alif maqsurah (`ى -> ي`) normalization.
  - Light Arabic prefix/suffix stemmer (`ال، و، ف، ب، ك، ل، ت` and `ين، ون، ات، ت، ه`) with root-initial protection (`StemVariants`) so high recall never drops unprefixed root initials.
  - Safe FTS5 query compiler supporting exact phrases (`"..."`), boolean logic (`AND`, `OR`, `NOT`, `-term`, parentheses), and proximity search (`"..."~N` and `NEAR(..., N)`).
- **Scholarly Filters & Reader (`internal/store`)**:
  - Filter by `book_id` (or `shamela_id` alias), `author_id`, `category`, `madhhab` (`hanafi`, `maliki`, `shafii`, `hanbali`, `tafsir`, `hadith`, `aqeedah`, `usul`), and Hijri author death era (`death_ah_min`–`death_ah_max` / `century_ah`, automatically excluding the `99999` living/unknown sentinel).
  - Read target pages with surrounding `prev_pages` / `next_pages` context window and hierarchical TOC breadcrumbs.
- **Hybrid Retrieval Ready (`internal/hybrid`)**:
  - Runs strictly on SQLite FTS5 BM25 by default (zero vector dependencies).
  - Enables `VectorBackend` + **Reciprocal Rank Fusion (RRF)** (`k = 60`) via `--hybrid` with either a **Qdrant** collection (`Maktabati/shamela-vectors`) or a lightweight pure-Go **int8 scalar-quantized `.svec` index**.
- **3 Interfaces in 1 Binary (`cmd/shamela-engine`)**:
  1. **CLI**: `pack list|pull`, `search`, `page`, `quran`, `books`, `authors`, `categories`, `health`, `cite`
  2. **MCP Server (`shamela-engine mcp` or `serve --with-mcp`)**: 12 read-only tools over `stdio` or Streamable HTTP
  3. **REST API (`shamela-engine serve --listen :8090`)**: JSON endpoints, `/openapi.json` (OpenAPI 3.1.0), `/health`, `/metrics` (Prometheus text v0.0.4), optional CORS, and optional mounted `/mcp`

---

## Canonical URI Contract

Every search result, page read, book summary, and formatted citation emits deterministic canonical URIs for downstream ecosystem interoperability:

| Corpus | Format | Example |
| :--- | :--- | :--- |
| Classical Book Page | `shamela:<book_id>:<vol>:<page>` | `shamela:1446:2:143` (or via `shamela_id` `1655` alias) |
| Al-Qur'an Verse | `quran:<surah>:<ayah>` | `quran:2:255` |

---

## Corpus Packs (`packs/manifest.json`)

Users do not need to download the entire 23 GB corpus upfront. Select the pack matching your disk, bandwidth, and scholarly workflow:

| Pack | Books | Pages / Chunks | Download Size | Upstream Source & License |
| :--- | :---: | :---: | :---: | :--- |
| `mini-smoke` | 4 | 738 pages | 1.13 MiB | `AuthenticIlm/Shamela4_Full_DB` (MIT) |
| `core-tafsir` | 6 | 41,403 pages | 127.89 MiB | `AuthenticIlm/Shamela4_Full_DB` (MIT) |
| `kutub-tisah` | 11 | 78,730 pages | 191.74 MiB | `AuthenticIlm/Shamela4_Full_DB` (MIT) |
| `four-madhahib` | 12 | 46,873 pages | 193.31 MiB | `AuthenticIlm/Shamela4_Full_DB` (MIT) |
| `aqeedah-usul` | 8 | 5,416 pages | 17.15 MiB | `AuthenticIlm/Shamela4_Full_DB` (MIT) |
| `full-shamela` | 8,589 | 12,338,231 chunks | 6.42 GiB (`.zst` stream -> ~23 GiB SQLite) | `Maktabati/shamela-bm25` (CC-BY-SA-4.0) |

Pass `--with-quran` on JSONL packs to ingest all **6,236 Quran verses** (`_meta/quran_verses.jsonl`), or pull individual works directly by Shamela ID with `--books 2970,2176`. All `AuthenticIlm/Shamela4_Full_DB` files and `Maktabati/shamela-bm25` `.zst` parts verify SHA-256 checksums automatically during download.

---

## Installation & Quickstart

### Pre-built Binaries & Container Image

Download static binaries (`linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, `windows/amd64`) and `SHA256SUMS.txt` from [GitHub Releases](https://github.com/ridloabelian/shamela-engine/releases), or pull the multi-arch container image:

```bash
docker pull ghcr.io/ridloabelian/shamela-engine:v0.2.0
```

### Build from Source (Go 1.26+)

```bash
go build -trimpath -ldflags="-s -w" -o shamela-engine ./cmd/shamela-engine
```

### 1. List and Pull a Pack (or Selective Books)

```bash
./shamela-engine pack list
./shamela-engine pack pull mini-smoke --out shamela.db --with-quran

# Pull specific books by Shamela book_id (resolved from manifest or HF catalog)
./shamela-engine pack pull --books 2970,2176 --out shamela.db
```

### 2. CLI Search, Page & Quran Reading, Catalog & Citations

```bash
# Search with light Arabic stemming + madhhab & Hijri death filters
./shamela-engine search "الطهارة الماء" --db shamela.db --madhhab shafii --death-min 150 --death-max 600

# Exact phrase & proximity search
./shamela-engine search '"الماء الدائم"' --db shamela.db --madhhab hanafi
./shamela-engine search '"الصلاة الوضوء"~5' --db shamela.db

# Read book page with +/-1 surrounding context pages and TOC breadcrumb
./shamela-engine page 4241 3 --db shamela.db --context 1

# Read Quran verses (single verse with context, or ayah range)
./shamela-engine quran 2:255 --db shamela.db --context 1
./shamela-engine quran 1:1-7 --db shamela.db

# Browse books, authors, categories, and database health
./shamela-engine books --db shamela.db --madhhab shafii
./shamela-engine authors --db shamela.db --death-min 150 --death-max 500
./shamela-engine categories --db shamela.db
./shamela-engine health --db shamela.db --json

# Format scholarly citations (arabic | academic | markdown)
./shamela-engine cite 4241 3 --db shamela.db --style arabic
./shamela-engine cite --uri quran:2:255 --db shamela.db --style academic
```

### 3. Start REST API (`:8090`, optionally with CORS & `/mcp`)

```bash
./shamela-engine serve --db shamela.db --listen :8090
# Unified REST + Streamable HTTP MCP + CORS:
./shamela-engine serve --db shamela.db --listen :8090 --with-mcp --cors-origin "*"
```

Endpoints:
- `GET /health` — DB mode (`native_fts5` or `bm25_chunks`), size, counts, FTS5 check (`503` if degraded)
- `GET /metrics` — Prometheus counters & latency histograms
- `GET /openapi.json` — OpenAPI 3.1.0 specification
- `GET /v1/search?q=...&madhhab=...&death_ah_min=...&death_ah_max=...&include_quran=true`
- `GET /v1/books?century_ah=4&madhhab=maliki`
- `GET /v1/books/{book_id}?toc=true`
- `GET /v1/books/{book_id}/pages/{page}?vol=1&context=1`
- `GET /v1/books/{book_id}/pages?vol=1&start=1&end=5`
- `GET /v1/quran/{surah}/{ayah}?context=1`
- `GET /v1/quran/{surah}?start=1&end=10`
- `GET /v1/authors?death_ah_min=150&death_ah_max=500`
- `GET /v1/categories`
- `GET /v1/cite/{book_id}/{page}?vol=1&style=arabic`
- `GET /v1/cite?uri=quran:2:255&style=academic`
- `POST|GET /mcp` — Streamable HTTP MCP endpoint when started with `--with-mcp`

---

## MCP Server Integration

Start over `stdio` (default) or Streamable HTTP (`--transport http --listen 127.0.0.1:8091`):

```bash
./shamela-engine mcp --db /path/to/shamela.db
```

Example MCP client configuration (`claude_desktop_config.json`, Cursor, or Antigravity):

```json
{
  "mcpServers": {
    "shamela-engine": {
      "command": "/usr/local/bin/shamela-engine",
      "args": ["mcp", "--db", "/data/shamela.db"]
    }
  }
}
```

Registered MCP Tools (all read-only annotated):

| Tool | Purpose |
| :--- | :--- |
| `search_pages` | Full-text BM25 / hybrid RRF search with scholarly filters & Quran toggle |
| `search_books` | Filter books by title, author, category, madhhab, or Hijri era |
| `search_authors` | Search classical authors and Hijri death years |
| `get_page` | Read a full page with `prev_pages` / `next_pages` context and TOC trail |
| `get_pages_range` | Read contiguous page slices (up to 50 pages per call) |
| `get_quran_verse` | Read a Quran verse (`surah`/`ayah` or `quran:<surah>:<ayah>`) with surrounding ayahs |
| `get_quran_range` | Read contiguous Quran verses (up to 50 ayahs per call) within a surah |
| `get_book_meta` | Fetch bibliographic card (`betaka`) and table of contents |
| `list_categories` | List Shamela categories, madhhab mappings, and book counts |
| `books_by_period` | Query works by `death_ah_min`/`death_ah_max` or `century_ah` |
| `format_citation` | Render `arabic`, `academic`, or `markdown` citations with canonical URI |
| `engine_health` | Check DB schema mode, size, FTS5 readiness, and corpus counts |

---

## Hybrid Retrieval (Optional `--hybrid` + RRF)

By default, `shamela-engine` runs purely on SQLite FTS5 BM25. To enable BM25 + dense vector retrieval (`Maktabati/shamela-vectors`, `intfloat/multilingual-e5-base`, 768 dims) combined via Reciprocal Rank Fusion (`k = 60`):

### Option A: Local Quantized Int8 Index (`.svec`) — Ideal for Low-RAM VPS

```bash
pip install pyarrow
python3 scripts/ingest_vectors.py shamela-00000.parquet --svec-out shamela.svec --book-ids 1446,4241

shamela-engine serve --db shamela.db --hybrid \
  --vector-index shamela.svec \
  --embed-url http://127.0.0.1:8080/embed \
  --embed-model intfloat/multilingual-e5-base
```

### Option B: Qdrant Backend

```bash
python3 scripts/ingest_vectors.py shamela-00000.parquet --qdrant-url http://127.0.0.1:6333 --qdrant-collection shamela

shamela-engine serve --db shamela.db --hybrid \
  --qdrant-url http://127.0.0.1:6333 \
  --qdrant-collection shamela \
  --embed-url http://127.0.0.1:8080/embed
```

---

## Docker (1-Command Deployment)

```bash
# 1. Pull your chosen pack into the persistent Docker volume (defaults to mini-smoke)
SHAMELA_PACK=mini-smoke docker compose --profile init run --rm shamela-init

# 2. Start the REST API service (mem_limit: 512m)
docker compose up -d
curl http://127.0.0.1:8090/health
```

---

## Measured Benchmarks

Measured on `linux/amd64` (AMD EPYC 9754, Go `1.27.4`, pure-Go `modernc.org/sqlite v1.64.0`, verified multi-book fixture store) via `go test -bench=. -benchmem ./internal/arabic ./internal/store ./internal/hybrid`:

| Benchmark | Latency (`ns/op`) | Allocations (`B/op`, `allocs/op`) |
| :--- | :---: | :---: |
| `BenchmarkNormalizeAndStem` | `13,845 ns/op` (`~13.8 µs`) | `1,696 B/op`, `54 allocs/op` |
| `BenchmarkSearchBM25` | `2,304,684 ns/op` (`~2.30 ms`) | `15,627 B/op`, `169 allocs/op` |
| `BenchmarkSearchFiltered` | `952,442 ns/op` (`~0.95 ms`) | `8,042 B/op`, `108 allocs/op` |
| `BenchmarkGetPage` | `261,921 ns/op` (`~0.26 ms`) | `14,529 B/op`, `180 allocs/op` |
| `BenchmarkFuseRRF` (150+150 docs) | `145,705 ns/op` (`~0.15 ms`) | `110,552 B/op`, `310 allocs/op` |

---

## Acknowledgments & Licenses

- **Code**: MIT License ([LICENSE](LICENSE)) — Ridlo Abelian.
- **Al-Maktaba al-Shamela**: All classical texts originate from the open digital library maintained by [shamela.ws](https://shamela.ws).
- **[AuthenticIlm/Shamela4_Full_DB](https://huggingface.co/datasets/AuthenticIlm/Shamela4_Full_DB)** (MIT): Per-book JSONL, metadata, TOC, and Quran verse dataset powering selective pack ingestion.
- **[Maktabati/shamela-bm25](https://huggingface.co/datasets/Maktabati/shamela-bm25)** (CC-BY-SA-4.0) & **[Maktabati/shamela-vectors](https://huggingface.co/datasets/Maktabati/shamela-vectors)** (CC-BY-4.0): Full 8,589-book FTS5 SQLite index and aligned E5 vector shards.
