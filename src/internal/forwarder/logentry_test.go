// Package forwarder tests for log line decoding and Datadog item conversion.
package forwarder

// Import testing for the standard test framework.
import "testing"

// TestParseLogLineSuccess checks a well-formed JSON line decodes correctly.
func TestParseLogLineSuccess(t *testing.T) {
	// Build a line matching what fetch-open-vulnerabilities' log_setup.py writes.
	line := []byte(`{"timestamp":"2026-09-19 10:00:00","level":"INFO","log_id":"abc-123","message":"hello","app":"fetch-open-vulnerabilities"}`)
	// Attempt to parse the line.
	entry, err := parseLogLine(line)
	// Fail the test if parsing unexpectedly returned an error.
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Verify every field was decoded correctly.
	if entry.LogID != "abc-123" || entry.Level != "INFO" || entry.Message != "hello" || entry.Application != "fetch-open-vulnerabilities" {
		t.Errorf("unexpected entry: %+v", entry)
	}
}

// TestParseLogLineRejectsInvalidJSON checks a malformed line is rejected, not panicked on.
func TestParseLogLineRejectsInvalidJSON(t *testing.T) {
	// Build a line that is not valid JSON at all.
	line := []byte(`not json`)
	// Attempt to parse the line and expect an error.
	if _, err := parseLogLine(line); err == nil {
		t.Fatal("expected an error for invalid JSON, got nil")
	}
}

// TestParseLogLineRequiresLogID checks a line without log_id is rejected.
func TestParseLogLineRequiresLogID(t *testing.T) {
	// Build a line that is valid JSON but omits log_id entirely.
	line := []byte(`{"timestamp":"2026-09-19 10:00:00","level":"INFO","message":"hello","app":"app"}`)
	// Attempt to parse the line and expect an error because log_id is required.
	if _, err := parseLogLine(line); err == nil {
		t.Fatal("expected an error for a missing log_id, got nil")
	}
}

// TestToHTTPLogItemDerivesFromApplication checks defaults come from the entry itself.
func TestToHTTPLogItemDerivesFromApplication(t *testing.T) {
	// Build an entry with no explicit tag overrides supplied.
	entry := LogEntry{
		Timestamp:   "2026-09-19 10:00:00",
		Level:       "ERROR",
		LogID:       "id-1",
		Message:     "boom",
		Application: "fetch-open-vulnerabilities",
	}
	// Convert the entry using empty tag overrides.
	item := entry.toHTTPLogItem(tags{})
	// Verify ddsource and service fell back to the application field.
	if item.GetDdsource() != "fetch-open-vulnerabilities" || item.GetService() != "fetch-open-vulnerabilities" {
		t.Errorf("expected ddsource/service derived from application, got ddsource=%q service=%q", item.GetDdsource(), item.GetService())
	}
	// Verify the message was carried through unchanged.
	if item.Message != "boom" {
		t.Errorf("Message = %q, want %q", item.Message, "boom")
	}
	// Verify the log_id was preserved as an additional property for cross-referencing.
	if item.AdditionalProperties["log_id"] != "id-1" {
		t.Errorf("AdditionalProperties[log_id] = %v, want %q", item.AdditionalProperties["log_id"], "id-1")
	}
	// Verify no ddtags/hostname were set, since none were configured.
	if item.Ddtags != nil || item.Hostname != nil {
		t.Errorf("expected no ddtags/hostname, got ddtags=%v hostname=%v", item.Ddtags, item.Hostname)
	}
}

// TestToHTTPLogItemAppliesTagOverrides checks the ddtags and hostname overrides apply.
//
// ddsource and service deliberately keep following the log line's own app
// field (see commit "update service value sent to dd to match app field in
// logs"), so the DDSource/DDService overrides are not expected to take effect.
func TestToHTTPLogItemAppliesTagOverrides(t *testing.T) {
	// Build a minimal entry.
	entry := LogEntry{LogID: "id-2", Message: "hi", Application: "app"}
	// Convert the entry with every override configured.
	item := entry.toHTTPLogItem(tags{source: "custom-source", service: "custom-service", ddtags: "env:prod", hostname: "host-1"})
	// Source and service follow the app field.
	if item.GetDdsource() != "app" || item.GetService() != "app" {
		t.Errorf("ddsource/service = %q/%q, want both derived from app", item.GetDdsource(), item.GetService())
	}
	if item.GetDdtags() != "env:prod" {
		t.Errorf("Ddtags = %q, want %q", item.GetDdtags(), "env:prod")
	}
	if item.GetHostname() != "host-1" {
		t.Errorf("Hostname = %q, want %q", item.GetHostname(), "host-1")
	}
}

// applogLine is a representative record from golang-applog / python-applog.
const applogLine = `{"timestamp":"2026-10-27T14:30:52.294+00:00","log_id":"3f2b","level":"ERROR","app":"readlane-backend","run_id":"r-1","logger":"service.content","module":"content_service","function":"(*ContentService).Generate","line":88,"message":"generation failed","pid":42,"extra":{"user_id":"u-1","request_id":"req-9","attempt":2},"exception":{"type":"*errors.errorString","message":"model timeout","traceback":"stack here"},"ddsource":"evil","hostname":"evil","status":"evil"}`

// TestParseLogLineCapturesStructuredFields checks applog's extra keys are kept.
func TestParseLogLineCapturesStructuredFields(t *testing.T) {
	entry, err := parseLogLine([]byte(applogLine))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Core keys map to dedicated fields and are not duplicated in Fields.
	if entry.Application != "readlane-backend" || entry.Level != "ERROR" || entry.LogID != "3f2b" {
		t.Errorf("core fields wrong: %+v", entry)
	}
	for _, core := range []string{"timestamp", "level", "log_id", "message", "app"} {
		if _, dup := entry.Fields[core]; dup {
			t.Errorf("core key %q must not be duplicated into Fields", core)
		}
	}
	// Datadog-reserved keys from the source line are never forwarded.
	for _, reserved := range []string{"ddsource", "hostname", "status"} {
		if _, kept := entry.Fields[reserved]; kept {
			t.Errorf("reserved key %q must be dropped", reserved)
		}
	}
	for _, want := range []string{"run_id", "logger", "module", "function", "line", "pid", "extra", "exception"} {
		if _, ok := entry.Fields[want]; !ok {
			t.Errorf("structured field %q was not captured: %v", want, entry.Fields)
		}
	}
}

// TestToHTTPLogItemForwardsStructuredFields checks the Datadog item carries them.
func TestToHTTPLogItemForwardsStructuredFields(t *testing.T) {
	entry, err := parseLogLine([]byte(applogLine))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	item := entry.toHTTPLogItem(tags{})
	props := item.AdditionalProperties
	// Identifiers are still forwarded exactly as before.
	if props["log_id"] != "3f2b" || props["level"] != "ERROR" || props["timestamp"] != "2026-10-27T14:30:52.294+00:00" {
		t.Errorf("identifiers changed: %v", props)
	}
	// Structured fields arrive as attributes, with extra kept nested so
	// Datadog exposes it as @extra.request_id, @extra.user_id, ...
	if props["run_id"] != "r-1" || props["logger"] != "service.content" || props["function"] != "(*ContentService).Generate" {
		t.Errorf("structured fields missing: %v", props)
	}
	if extra, ok := props["extra"].(map[string]any); !ok || extra["request_id"] != "req-9" {
		t.Errorf("extra not forwarded intact: %v", props["extra"])
	}
	// exception becomes Datadog's standard error.* attributes.
	errAttrs, ok := props["error"].(map[string]interface{})
	if !ok || errAttrs["kind"] != "*errors.errorString" || errAttrs["message"] != "model timeout" || errAttrs["stack"] != "stack here" {
		t.Errorf("error attributes = %v", props["error"])
	}
	if _, raw := props["exception"]; raw {
		t.Errorf("the raw exception object should be replaced by error.*")
	}
	// Reserved keys from the source line never override forwarder-set values.
	if item.GetService() != "readlane-backend" || item.GetDdsource() != "readlane-backend" || item.Hostname != nil {
		t.Errorf("reserved source keys leaked: service=%q ddsource=%q hostname=%v", item.GetService(), item.GetDdsource(), item.Hostname)
	}
	if item.Message != "" && item.Message != entry.Message {
		t.Errorf("message = %q", item.Message)
	}
}

// TestToHTTPLogItemOmitsEmptyExceptionParts checks null parts are not forwarded.
func TestToHTTPLogItemOmitsEmptyExceptionParts(t *testing.T) {
	entry, err := parseLogLine([]byte(`{"timestamp":"t","log_id":"x","level":"ERROR","app":"a","message":"m","exception":{"type":"E","message":"boom"}}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	errAttrs := entry.toHTTPLogItem(tags{}).AdditionalProperties["error"].(map[string]interface{})
	if _, hasStack := errAttrs["stack"]; hasStack || errAttrs["kind"] != "E" {
		t.Errorf("error attributes = %v", errAttrs)
	}
	// A line with an empty exception object yields no error attribute at all.
	entry, _ = parseLogLine([]byte(`{"timestamp":"t","log_id":"x","level":"ERROR","app":"a","message":"m","exception":{}}`))
	if _, has := entry.toHTTPLogItem(tags{}).AdditionalProperties["error"]; has {
		t.Errorf("empty exception must not produce an error attribute")
	}
}

// TestPlainLinesCarryNoExtraAttributes checks old-style lines still forward cleanly.
func TestPlainLinesCarryNoExtraAttributes(t *testing.T) {
	entry, err := parseLogLine([]byte(`{"timestamp":"t","level":"INFO","log_id":"id","message":"hello","app":"a"}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	props := entry.toHTTPLogItem(tags{}).AdditionalProperties
	if len(props) != 3 {
		t.Errorf("a plain line must forward exactly log_id, level and timestamp, got %v", props)
	}
}
