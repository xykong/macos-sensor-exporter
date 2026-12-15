//go:build darwin

package gui

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestGUIJSONRedactsUserAndUIDUnlessExportUserEnabled verifies R09:
// --gui-export-user=false must redact consoleUser, consoleUid, and sessionUid in JSON too.
func TestGUIJSONRedactsUserAndUIDUnlessExportUserEnabled(t *testing.T) {
	raw := rawSession{
		user:          "ci_runner",
		uid:           501,
		hasUser:       true,
		hasCGSession:  true,
		hasOnConsole:  true,
		onConsole:     true,
		hasLoginDone:  true,
		loginDone:     true,
		hasSessionUID: true,
		sessionUID:    501,
	}

	redacted := buildSessionInfo(raw, false)
	if !redacted.Active || !redacted.SessionMatchesConsole {
		t.Fatalf("expected active=true and sessionMatchesConsole=true even when redacted")
	}
	b, err := json.Marshal(redacted)
	if err != nil {
		t.Fatalf("marshal redacted: %v", err)
	}
	js := string(b)
	for _, forbidden := range []string{"ci_runner", "consoleUser", "consoleUid", "sessionUid"} {
		if strings.Contains(js, forbidden) {
			t.Errorf("R09 violation: redacted JSON contains %q: %s", forbidden, js)
		}
	}

	optedIn := buildSessionInfo(raw, true)
	if optedIn.ConsoleUser != "ci_runner" || optedIn.ConsoleUID != 501 || optedIn.SessionUID != 501 {
		t.Fatalf("opted-in identity missing: %+v", optedIn)
	}
}

// TestGUIPartialQuartzDictionaryPreservesFieldValidity verifies R10:
// individual Quartz keys track validity independently, and switched-out user sessions
// are distinguished via SessionMatchesConsole.
func TestGUIPartialQuartzDictionaryPreservesFieldValidity(t *testing.T) {
	info := buildSessionInfo(rawSession{
		user:          "console_user",
		uid:           501,
		hasUser:       true,
		hasCGSession:  true,
		hasOnConsole:  true,
		onConsole:     false,
		hasLoginDone:  false, // absent key must stay HasLoginDone=false
		hasSessionUID: true,
		sessionUID:    502, // switched-out background agent UID != console UID
	}, false)

	if !info.HasOnConsole || info.HasLoginDone {
		t.Fatalf("expected HasOnConsole=true and HasLoginDone=false, got %+v", info)
	}
	if info.SessionMatchesConsole {
		t.Fatalf("switched-out agent UID 502 != console UID 501 must set SessionMatchesConsole=false")
	}
}
