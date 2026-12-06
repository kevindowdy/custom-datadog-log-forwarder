// Package forwarder: this file orchestrates one end-to-end forwarder run.
package forwarder

// Import errors to join per-day failures into one error.
import "errors"

// Import fmt to build descriptive error messages.
import "fmt"

// Import log to report warnings that don't stop the run.
import "log"

// Import time to timestamp the run and resolve today's files.
import "time"

// Import the Datadog v2 API types for the sender function signature.
import "github.com/DataDog/datadog-api-client-go/v2/api/datadogV2"

// Import this module's config package for the resolved settings type.
import "github.com/kevindowdy/custom-datadog-log-forwarder/src/internal/config"

// Summary reports what one forwarder run accomplished, for logging/exit codes.
type Summary struct {
	// NewLogsFound is how many not-yet-sent log lines ParseLogs found.
	NewLogsFound int
	// LogsSent is how many of those were confirmed delivered to Datadog.
	LogsSent int
	// Warnings lists lines that were skipped because they couldn't be parsed.
	Warnings []string
}

// Run executes one full forwarder pass: prune stale tracking files, then for
// each day to scan (today, plus yesterday during the post-midnight grace
// window) load that day's dedup set, parse its source log file, send whatever
// is new, and persist every confirmed-sent log ID so it is never forwarded
// twice.
//
// The source log file is only ever opened for reading; Run never deletes,
// truncates, or otherwise modifies it, so it is always safe to run
// concurrently with whatever process keeps appending to that file.
//
// A failure scanning one day never prevents the other day from being
// forwarded; the failures are joined into the returned error.
func Run(cfg config.Config, send func(items []datadogV2.HTTPLogItem) error, now time.Time) (Summary, error) {
	// Prune stale dedup tracking files first; a failure here is logged but
	// never blocks forwarding, since it only affects future disk usage.
	if err := PruneOldSentFiles(cfg.LogsSentDir, cfg.LogsSentRetention, now); err != nil {
		log.Printf("warning: failed to prune old sent-log tracking files: %v", err)
	}

	// Accumulate one combined summary across every scanned day.
	var total Summary
	// Collect per-day failures so one bad day cannot hide the other.
	var errs []error
	// Scan the oldest day first so logs are forwarded roughly in order.
	for _, day := range daysToScan(cfg, now) {
		// Forward everything new for this day.
		summary, err := runDay(cfg, send, day)
		// Fold this day's counters into the total.
		total.NewLogsFound += summary.NewLogsFound
		total.LogsSent += summary.LogsSent
		total.Warnings = append(total.Warnings, summary.Warnings...)
		// Remember the failure and carry on to the next day.
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", day.Format("2006-01-02"), err))
		}
	}
	// errors.Join returns nil when no day failed.
	return total, errors.Join(errs...)
}

// daysToScan returns the days whose log files should be read this run: today
// always, and yesterday while now is still within the rollover grace window
// after local midnight.
//
// Applications roll to a new file at midnight, but the last run before
// midnight can precede the final lines written to the old file. Reading the
// old file for a little while after the roll collects those stragglers; the
// per-day dedup store guarantees nothing is sent twice.
func daysToScan(cfg config.Config, now time.Time) []time.Time {
	// Look back only when the feature is enabled.
	if cfg.RolloverGrace > 0 {
		// Midnight at the start of now's calendar day, in now's own zone.
		midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		// Still inside the grace window: scan yesterday before today.
		if now.Sub(midnight) < cfg.RolloverGrace {
			return []time.Time{now.AddDate(0, 0, -1), now}
		}
	}
	// Outside the window (or look-back disabled) only today is scanned.
	return []time.Time{now}
}

// runDay forwards the not-yet-sent log lines of the single day that day falls
// on, using that day's own dedup tracking file.
func runDay(cfg config.Config, send func(items []datadogV2.HTTPLogItem) error, day time.Time) (Summary, error) {
	// Resolve this day's dedup tracking store.
	store := NewSentStore(cfg.LogsSentDir, day)
	// Load the set of log IDs already forwarded for this day.
	alreadySent, err := store.Load()
	// A failure to load the dedup set is fatal: proceeding could double-send.
	if err != nil {
		return Summary{}, fmt.Errorf("load sent-log tracking store: %w", err)
	}

	// Parse the source log file for lines not yet in alreadySent.
	result, err := ParseLogs(cfg, alreadySent, day)
	// A failure to read the log file at all (beyond "not found") is fatal.
	if err != nil {
		return Summary{}, fmt.Errorf("parse log file: %w", err)
	}
	// Surface every malformed-line warning so an operator can investigate.
	for _, warning := range result.Warnings {
		log.Printf("warning: skipping unparseable log line: %s", warning)
	}

	// Build the summary now so it's populated even on an early return below.
	summary := Summary{NewLogsFound: len(result.Logs), Warnings: result.Warnings}

	// Nothing new to send; report success without touching the network.
	if len(result.Logs) == 0 {
		return summary, nil
	}

	// Send the new logs to Datadog in size-bounded batches.
	sentIDs, sendErr := SendLogs(send, result.Logs, cfg.BatchMaxItems, cfg.BatchMaxBytes)
	// Persist every confirmed-sent ID regardless of sendErr, so a partial
	// failure never causes an already-delivered log to be resent next run.
	if appendErr := store.Append(sentIDs); appendErr != nil {
		// Losing this bookkeeping risks duplicate sends next run, so it is
		// folded into the returned error rather than only logged.
		if sendErr != nil {
			return summary, fmt.Errorf("send failed (%v) and failed to persist %d confirmed-sent id(s): %w", sendErr, len(sentIDs), appendErr)
		}
		return summary, fmt.Errorf("failed to persist %d confirmed-sent id(s): %w", len(sentIDs), appendErr)
	}
	// Record how many logs were actually confirmed sent.
	summary.LogsSent = len(sentIDs)
	// Surface the send error, if any, now that its progress is safely persisted.
	if sendErr != nil {
		return summary, fmt.Errorf("send logs to datadog: %w", sendErr)
	}
	// Report full success.
	return summary, nil
}
