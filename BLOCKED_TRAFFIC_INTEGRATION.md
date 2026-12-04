# Traffic Extractor Integration

The stable Monitoring Dashboard `v1.3.0` includes an integrated Traffic Extractor, originally based on Illumio Blocked Traffic Extractor `v1.5.0` and enhanced throughout the dashboard's release-candidate cycle.

## User experience

The Monitoring Dashboard remains at `/`. The integrated extractor is available at `/blocked-traffic/` with its complete workspace:

- Extractor and policy-object discovery
- Blocked-only or all-policy-decision traffic extraction
- Single- and multi-CSV import with exact-row deduplication
- Configurable primary and secondary label dimensions
- Analytics dashboard and month-over-month service trends
- Heatmap explorer
- Configurable executive-summary and image exports
- Saved datasets
- Report templates, schedules, run history, and delivery destinations

Navigation links connect the dashboard, settings, drilldowns, reports, executive view, and extractor workspaces. The shared left-navigation group is labeled **Traffic** because the extractor supports both blocked-only and all-policy-decision scopes; the `/blocked-traffic/...` route prefix remains unchanged for backward compatibility.

The traffic-scope selector defaults to `blocked` for backward compatibility. Selecting `all` sends an empty `policy_decisions` filter to the PCE, which returns allowed, potentially blocked, blocked, and unknown flows. The CSV records the active policy decision, draft policy decision, and selected scope. Profiles and automation templates retain the selection independently. Analytics continue to use the established endpoint/service identity for unique connections, so the same connection appearing under multiple policy decisions contributes its flows without being counted as multiple unique connections.

Sources, destinations, and services are independently optional. Either endpoint can be left unrestricted, including searches with only exclusions or only a traffic scope. The extractor sends one empty include group (`[[]]`) for each unrestricted endpoint and keeps service filters flat. If an entered filter cannot be resolved, the extractor identifies the field and stops before submitting any traffic queries rather than silently dropping a restriction.

All-traffic queries can be substantially larger. When the PCE reports truncation at the requested 200,000-row maximum, the extractor automatically subdivides the affected time window. If a window still cannot complete, successfully completed windows are saved in a marked partial CSV with a companion coverage file identifying missing windows. Failed or cancelled runs do not silently discard completed data; disk-write failures are reported separately. Downloads and CSV imports have no fixed total-byte limit, but available memory and temporary disk space still apply.

Manual profiles and automation templates can exclude services independently of their service inclusion filter. Exclusions accept discovered PCE service names and explicit protocol/port values such as `TCP:22`, `TCP:1024-2048`, or `UDP:5355`.

Dashboard collection and traffic extraction run concurrently in independent Go workers. They use separate credentials, HTTP clients, contexts, retry state, and progress state, so a dashboard refresh never cancels or replaces an extraction request. Because both functions ultimately reach the same PCE, the extractor also emits periodic per-chunk PCE heartbeats and retains its chunk timeout/retry safeguards to make server-side queueing or throttling visible without pausing dashboard collection.

## Running multi-day extractions

Manual and scheduled traffic extractions have no whole-run time limit. Each PCE query attempt still has its own timeout. You can leave the page or lock the screen; keep the dashboard process running and the machine awake. Data is aggregated in memory until the CSV is written, so restarting the dashboard or computer does not resume the job. To stop deliberately, use **Cancel** and wait for the save confirmation. For independently saved segments, use non-overlapping date ranges and import the resulting CSVs together.

By default an oversized query is split into smaller windows to obtain complete results. If you can accept incomplete totals, enable **Keep available rows from persistently oversized windows (partial export)** in the extractor or report template. If splitting does not reduce the reported match count or further splitting is not possible, it downloads the available rows from the existing query. Progress distinguishes complete, capped, and missing coverage. Capped data is saved as `_PARTIAL.csv` with an adjacent `.extraction.json` recording each affected window and its row counts. Partial runs are not successful scheduled deliveries or comparison baselines.

Progress includes elapsed time and, after enough original chunks finish, estimated time remaining. This is a rolling estimate, not a deadline: dense windows can require more queries than quiet ones.

## Credential boundary

The two functions intentionally keep independent Illumio credentials.

| Function | Credential source | Used for |
|---|---|---|
| Monitoring Dashboard | `config.json` (`pce_url`, `org_id`, `api_key`, `api_secret`) | Continuous VEN, workload, tampering, policy, and dashboard blocked-traffic collection |
| Blocked Traffic Extractor | Saved PCE profiles in the platform user configuration directory | Interactive extraction, policy-object discovery, and scheduled extractor templates |

The embedded extractor does not read, copy, or fall back to dashboard credentials. A user must explicitly create or select an extractor PCE profile even when both functions connect to the same PCE.

Interactive PCE operations accept only a saved profile name. PCE URLs and credentials submitted with an extraction request are ignored, preventing request-time network destination substitution. Saved non-loopback PCE origins must use HTTPS; HTTP remains available only for loopback development endpoints.

On Linux, integrated extractor state is normally stored below `$XDG_CONFIG_HOME/illumio-monitoring-dashboard-extractor` or `~/.config/illumio-monitoring-dashboard-extractor`. Equivalent platform user-configuration locations are used on Windows and macOS. Profile and automation files are created with private permissions where the platform supports them.

The integrated module intentionally does not reuse the standalone Blocked Traffic Extractor's configuration directory. This prevents an independently running extractor and the dashboard from executing the same scheduled templates or writing the same state files concurrently.

## Route boundary

All extractor browser and API routes are namespaced:

- Pages: `/blocked-traffic/`, `/blocked-traffic/summary`, `/blocked-traffic/heatmaps`, `/blocked-traffic/executive-summary`, `/blocked-traffic/automation`
- APIs: `/blocked-traffic/api/...`
- Assets: `/blocked-traffic/assets/...`

The module uses same-origin checks for state-changing calls and additionally requires a localhost host name or loopback address. If the dashboard listener is exposed on a network interface, remote users can use dashboard functions but receive `403 Forbidden` for `/blocked-traffic/...`. The stable release preserves this localhost-only extractor security boundary.

Extractor artifact operations use Go's root-confined filesystem API. Output filenames cannot traverse outside their selected absolute directory, symlink escapes are rejected, existing artifacts are never overwritten, shared-folder destinations must already exist, SFTP remote paths are normalized and traversal-free, and email delivery uses parsed addresses plus encoded headers and body content.

## Source and maintenance

The initial integration is based on `ModularDevLabs/Illumio-Blocked-Traffic-Extractor` tag `v1.5.0`, commit `60ca5b4c5bfbd910ae47d9c9884811d868f070f1`. Its Go code and embedded frontend live under `internal/extractor` so its state and route behavior remain encapsulated.

Future extractor updates should be ported into that package, then have absolute browser routes rebased to `/blocked-traffic` and the integration test suite run before publishing another dashboard release.

Building from source requires Go 1.26 or newer; the module pins Go 1.26.8. Published binaries remain self-contained.
