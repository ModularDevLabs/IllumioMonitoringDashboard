# v1.4.0-rc.6 — Multi-day traffic extraction and exact analytics

Testing prerelease for the Monitoring Dashboard with integrated Traffic Extractor. This does not replace the stable release.

- Manual and scheduled extractions no longer expire after 24 hours. Keep the process running and the machine awake: data is held until the CSV is written, and restart/resume is not supported. To stop a long job, use Cancel and wait for the save confirmation.
- **Exact collection remains the default.** Requested time windows, the exact-mode subdivision rules, traffic scope, connection identity, CSV columns, and monthly observed/active calculations are unchanged. No sampling, coarsening, or learned query window sizes.
- More promptly detect completion of working jobs, back off when queued or throttled, and retry transient result downloads from the same job without retaining rows from a failed attempt. Valid HTTP 200 creation responses identifying a job are accepted. Run logs summarize PCE jobs, polls and download attempts.
- Reduced allocation during traffic decoding and report generation; ranked lists retain only their exact winners. The progress view reconnects after a screen lock, shows elapsed/estimated remaining time and separates fully covered, partial, missing and unstarted work.
- An **optional, off-by-default** setting can retain available rows from persistently capped windows. Opting in can produce incomplete totals. Such results are marked partial in the CSV and coverage manifest and do not trigger successful scheduled deliveries.
- Release checks compare exact CSV headers/rows (ignoring only unspecified row order), full insights, coverage, duplicate handling, and submitted query windows on synthetic PCE responses against v1.4.0-rc.5 in exact mode and against the pre-optimization build in optional partial mode. No customer traffic or PCE credentials are required for these tests.

For a like-for-like test, choose the same explicit UTC date range, chunk interval, scope, exclusions, and analysis dimensions. Leave **Keep available rows from persistently oversized windows** unchecked.

Versioned binaries are attached for Windows x64, Linux x64, Intel macOS and Apple Silicon macOS, with `SHA256SUMS.txt` for verification.
