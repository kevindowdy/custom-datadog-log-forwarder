// Package forwarder reads the application log file, dedupes lines against a
// per-day tracking file, and prepares/sends Datadog log items.
package forwarder

// Import encoding/json to decode each log line written by the source app.
import (
	"encoding/json"
	"fmt"

	"github.com/DataDog/datadog-api-client-go/v2/api/datadog"
	"github.com/DataDog/datadog-api-client-go/v2/api/datadogV2"
) // Import fmt to build descriptive parse-error messages.

// Import the Datadog API types for the outbound log item shape.

// Import the Datadog v2 API types for the outbound log item shape.

// LogEntry mirrors one JSON log line written by the source application.
type LogEntry struct {
	// Timestamp is the human-readable time the source app recorded the line at.
	Timestamp string `json:"timestamp"`
	// Level is the log severity, e.g. "INFO" or "ERROR".
	Level string `json:"level"`
	// LogID is the unique identifier the forwarder dedupes on.
	LogID string `json:"log_id"`
	// Message is the human-readable log message.
	Message string `json:"message"`
	// Application is the name of the app that produced the line.
	Application string `json:"app"`
	// Fields holds every other top-level key of the line (run_id, logger,
	// module, function, line, pid, extra, exception, ...), so the structured
	// attributes written by applog reach Datadog as searchable facets.
	Fields map[string]any `json:"-"`
}

// coreKeys are the line keys already mapped onto dedicated log item fields.
var coreKeys = map[string]bool{
	"timestamp": true,
	"level":     true,
	"log_id":    true,
	"message":   true,
	"app":       true,
}

// reservedKeys are top-level keys Datadog interprets specially on submit;
// forwarding a source field with one of these names could clobber the values
// this forwarder sets deliberately, so such fields are not forwarded.
var reservedKeys = map[string]bool{
	"ddsource": true,
	"ddtags":   true,
	"hostname": true,
	"service":  true,
	"message":  true,
	"status":   true,
}

// UiPath log shape
type UiPathLog struct {
	Message     string `json:"message"`
	Level       string `json:"level"`
	FileName    string `json:"fileName"`
	ProcessName string `json:"processName"`
}

// ParsedLog pairs a Datadog log item with the source LogID used for dedup bookkeeping.
type ParsedLog struct {
	// Item is the Datadog log item ready to submit.
	Item datadogV2.HTTPLogItem
	// LogID is the identifier to record as sent once Item is delivered.
	LogID string
}

// parseLogLine decodes one raw JSON log line into a LogEntry.
func parseLogLine(line []byte) (LogEntry, error) {
	// Declare the entry that will hold the decoded fields.
	var entry LogEntry
	// Attempt to unmarshal the line as JSON into the entry.
	if err := json.Unmarshal(line, &entry); err != nil {
		// Wrap the decode error with context for the caller/log message.
		return LogEntry{}, fmt.Errorf("decode log line as JSON: %w", err)
	}
	// Require a non-empty log_id, since dedup depends entirely on it.
	if entry.LogID == "" {
		return LogEntry{}, fmt.Errorf("log line is missing a log_id field")
	}
	// Decode the same line again as a generic object to capture extra fields.
	var all map[string]any
	// The first decode succeeded, so this one only fails on non-object JSON
	// (for example a bare string), which has no extra fields to keep.
	if err := json.Unmarshal(line, &all); err == nil {
		// Keep every key that isn't already mapped to a dedicated field.
		for key, value := range all {
			if coreKeys[key] || reservedKeys[key] {
				continue
			}
			// Allocate lazily so plain lines carry no empty map.
			if entry.Fields == nil {
				entry.Fields = make(map[string]any)
			}
			entry.Fields[key] = value
		}
	}
	// Return the successfully decoded entry.
	return entry, nil
}

// tags holds the optional Datadog tag overrides applied to every forwarded log.
type tags struct {
	// source overrides ddsource; empty means "derive from the entry".
	source string
	// service overrides service; empty means "derive from the entry".
	service string
	// ddtags is the optional comma-separated ddtags string.
	ddtags string
	// hostname overrides hostname; empty means "leave unset".
	hostname string
}

// toHTTPLogItem converts a LogEntry into the Datadog API's log item shape.
func (e LogEntry) toHTTPLogItem(t tags) datadogV2.HTTPLogItem {

	item := datadogV2.HTTPLogItem{}

	// Check if the service is set (if not, the log is likely fully coming from UiPath)
	service := e.Application

	// UiPath logs include nested structure incompatiible with fully custom log structure
	// exception to extract the inner message also and build the
	if service == "" {

		var log UiPathLog

		if err := json.Unmarshal([]byte(e.Message), &log); err != nil {
			fmt.Println("Error parsing message:", err)
		}

		// Build the log item using the message as the primary body text.
		item = datadogV2.HTTPLogItem{
			Ddsource: datadog.PtrString(log.ProcessName),
			Service:  datadog.PtrString(log.ProcessName),
			Message:  log.Message,
			// UiPath lines carry no structured fields beyond the core three.
			AdditionalProperties: e.additionalProperties(),
		}

	} else {

		// Build the log item using the message as the primary body text.
		item = datadogV2.HTTPLogItem{
			Ddsource: datadog.PtrString(service),
			Service:  datadog.PtrString(service),
			Message:  e.Message,
			// Forward the core identifiers plus every structured field.
			AdditionalProperties: e.additionalProperties(),
		}

	}

	// Attach ddtags only when the caller configured one, to avoid an empty tag string.
	if t.ddtags != "" {
		item.Ddtags = datadog.PtrString(t.ddtags)
	}
	// Attach hostname only when the caller configured one.
	if t.hostname != "" {
		item.Hostname = datadog.PtrString(t.hostname)
	}
	// Return the fully built log item.
	return item
}

// additionalProperties builds the custom attributes sent alongside the message.
//
// It always carries log_id, level and timestamp, then every structured field
// the source line had (run_id, logger, extra, ...). An applog "exception"
// object is translated to Datadog's standard error.kind / error.message /
// error.stack attributes so Error Tracking and the built-in error facets work.
func (e LogEntry) additionalProperties() map[string]interface{} {
	// Start with the three identifiers that were always forwarded.
	props := map[string]interface{}{
		// Preserve the log_id on the forwarded log for cross-referencing in Datadog.
		"log_id": e.LogID,
		// Preserve the original level as a facet distinct from Datadog's own status.
		"level": e.Level,
		// Preserve the source application's own timestamp string as reported.
		"timestamp": e.Timestamp,
	}
	// Copy every remaining structured field from the source line.
	for key, value := range e.Fields {
		// The exception object is re-shaped below instead of copied verbatim.
		if key == "exception" {
			continue
		}
		// Never let a source field overwrite one of the identifiers above.
		if _, taken := props[key]; taken {
			continue
		}
		props[key] = value
	}
	// Translate applog's exception object into Datadog's standard error attributes.
	if exception, ok := e.Fields["exception"].(map[string]any); ok {
		errorAttrs := map[string]interface{}{}
		// Only forward the parts that are present; Datadog dislikes null attributes.
		for from, to := range map[string]string{"type": "kind", "message": "message", "traceback": "stack"} {
			if value, present := exception[from]; present && value != nil {
				errorAttrs[to] = value
			}
		}
		// Skip the attribute entirely when the exception object was empty.
		if len(errorAttrs) > 0 {
			props["error"] = errorAttrs
		}
	}
	// Return the finished attribute map.
	return props
}
