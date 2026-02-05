# Go Web Checker

Batch-checks website availability from an Excel file and writes a styled Excel report with status and response time.

**Features**
- Reads URLs from the first sheet of an `.xlsx` file.
- Uses `HEAD` requests with automatic fallback to `GET` for servers that reject `HEAD`.
- Adds `https://` when a scheme is missing, with an optional `http://` fallback.
- Concurrent checks via worker pool.
- Color-coded output report.

**Input**
- Default input file: `list.xlsx`
- First sheet is used.
- Header row is optional. If present, headers should be `name` and `url` (case-insensitive).
- If no header row, column A is Name and column B is URL.

Example input layout:

```
| Name        | URL                 |
| Acme        | https://example.com |
| Internal    | intranet.local      |
| Missing URL |                     |
```

**Output**
- Default output file: `result.xlsx`
- Columns: Name, URL, Status, Response Time (ms)

Status values include:
- `ONLINE (200)` for 2xx/3xx responses
- `OFFLINE (404)` for 4xx/5xx responses
- `TIMEOUT`
- `BAD_URL`
- `MISSING_URL`

**Usage**

```bash
go run . -in list.xlsx -out result.xlsx -workers 10 -timeout 5
```

Flags:
- `-in` input `.xlsx` path (default: `list.xlsx`)
- `-out` output `.xlsx` path (default: `result.xlsx`)
- `-workers` number of concurrent workers (default: `10`)
- `-timeout` per-request timeout in seconds (default: `5`)
- `-insecure` skip TLS certificate verification (default: `false`)

**Notes**
- Only the first sheet is read.
- URLs without a scheme are tried as `https://...` and, if offline, retried as `http://...`.
- Response time is measured for the request that produced the final status.
