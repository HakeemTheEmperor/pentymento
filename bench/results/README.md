# Benchmark results

Each directory is one published run of `make bench`, named by date and scale:

| File | What |
| --- | --- |
| `environment.json` | The instance type, region, CPU, memory, disk, kernel and every tool's version |
| `raw.jsonl` | One JSON line per measurement and run, failures included |
| `summary.md` | Every metric and tool: medians with minimum and maximum |
| `logs/` | The agent's and the tools' logs from the run |
| `notes.md` | When a run was not one `make bench`: how it was put together, and what to know reading it |

README's "By the numbers" is written from the newest directory by `make bench-report`.

Published: [2026-12-07-i4i.2xlarge](2026-12-07-i4i.2xlarge/notes.md), one run of each measurement, put together from five runs on two machines.
