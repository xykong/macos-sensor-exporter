//go:build darwin

package gui

/*
#cgo LDFLAGS: -framework CoreFoundation -framework SystemConfiguration -framework CoreGraphics
#include <stdint.h>
#include <string.h>
#include <CoreFoundation/CoreFoundation.h>
#include <SystemConfiguration/SystemConfiguration.h>
#include <CoreGraphics/CoreGraphics.h>

typedef struct {
	char     user[128];
	uint32_t uid;
	int      has_user;
	int      has_cg_session;
	int      has_on_console;
	int      on_console;
	int      has_login_done;
	int      login_done;
	int      has_session_uid;
	uint32_t session_uid;
} mse_gui_session_t;

static int mse_gui_copy_cfstr(CFStringRef str, char *dst, size_t dst_size) {
	if (str == NULL || dst == NULL || dst_size < 2) {
		return 0;
	}
	CFIndex len = CFStringGetLength(str);
	CFIndex used = 0;
	CFStringGetBytes(
		str,
		CFRangeMake(0, len),
		kCFStringEncodingUTF8,
		'?',
		false,
		(UInt8 *)dst,
		(CFIndex)(dst_size - 1),
		&used
	);
	if (used < 0 || (size_t)used >= dst_size) {
		used = 0;
	}
	dst[used] = '\0';
	return used > 0;
}

static void mse_gui_read_session(mse_gui_session_t *out) {
	if (out == NULL) {
		return;
	}
	memset(out, 0, sizeof(*out));

	uid_t uid = 0;
	gid_t gid = 0;
	CFStringRef user = SCDynamicStoreCopyConsoleUser(NULL, &uid, &gid);
	if (user != NULL) {
		if (mse_gui_copy_cfstr(user, out->user, sizeof(out->user))) {
			out->has_user = 1;
			out->uid = (uint32_t)uid;
		}
		CFRelease(user);
	}

	// CGSessionCopyCurrentDictionary returns NULL outside a GUI session (e.g. LaunchDaemon).
	// Track each Quartz field's validity independently so absent keys never collapse into false.
	CFDictionaryRef sess = CGSessionCopyCurrentDictionary();
	if (sess != NULL) {
		out->has_cg_session = 1;
		CFTypeRef b1 = CFDictionaryGetValue(sess, kCGSessionOnConsoleKey);
		if (b1 != NULL && CFGetTypeID(b1) == CFBooleanGetTypeID()) {
			out->has_on_console = 1;
			out->on_console = CFBooleanGetValue((CFBooleanRef)b1) ? 1 : 0;
		}
		CFTypeRef b2 = CFDictionaryGetValue(sess, kCGSessionLoginDoneKey);
		if (b2 != NULL && CFGetTypeID(b2) == CFBooleanGetTypeID()) {
			out->has_login_done = 1;
			out->login_done = CFBooleanGetValue((CFBooleanRef)b2) ? 1 : 0;
		}
		CFTypeRef suid = CFDictionaryGetValue(sess, kCGSessionUserIDKey);
		if (suid != NULL && CFGetTypeID(suid) == CFNumberGetTypeID()) {
			int64_t sv = 0;
			if (CFNumberGetValue((CFNumberRef)suid, kCFNumberSInt64Type, &sv) && sv >= 0) {
				out->has_session_uid = 1;
				out->session_uid = (uint32_t)sv;
			}
		}
		CFRelease(sess);
	}
}
*/
import "C"

import (
	"context"
	"strings"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

type rawSession struct {
	user          string
	uid           uint32
	hasUser       bool
	hasCGSession  bool
	hasOnConsole  bool
	onConsole     bool
	hasLoginDone  bool
	loginDone     bool
	hasSessionUID bool
	sessionUID    uint32
}

// Collector is an opt-in collector that reports whether an interactive macOS
// desktop console user session is currently logged in (useful for GUI CI nodes).
// Uses public SystemConfiguration/CoreGraphics APIs with zero private WindowServer IPC.
type Collector struct {
	exportUser bool
}

func NewCollector(exportUser bool) *Collector {
	return &Collector{exportUser: exportUser}
}

func (c *Collector) Name() string         { return "gui" }
func (c *Collector) DefaultEnabled() bool { return false }

func (c *Collector) Collect(_ context.Context, snap *model.Snapshot) (uint64, error) {
	var raw C.mse_gui_session_t
	C.mse_gui_read_session(&raw)

	snap.GUISession = buildSessionInfo(rawSession{
		user:          strings.ToValidUTF8(strings.TrimSpace(C.GoString(&raw.user[0])), "?"),
		uid:           uint32(raw.uid),
		hasUser:       raw.has_user != 0,
		hasCGSession:  raw.has_cg_session != 0,
		hasOnConsole:  raw.has_on_console != 0,
		onConsole:     raw.on_console != 0,
		hasLoginDone:  raw.has_login_done != 0,
		loginDone:     raw.login_done != 0,
		hasSessionUID: raw.has_session_uid != 0,
		sessionUID:    uint32(raw.session_uid),
	}, c.exportUser)
	return 0, nil
}

// buildSessionInfo translates raw OS session fields into GUISessionInfo, enforcing
// strict identity redaction (in JSON, table, and Prometheus) unless exportUser is true.
func buildSessionInfo(r rawSession, exportUser bool) model.GUISessionInfo {
	active := r.hasUser && r.user != "" && r.user != "loginwindow" && r.user != "_mbsetupuser"
	matchesConsole := r.hasUser && r.hasSessionUID && r.uid == r.sessionUID

	info := model.GUISessionInfo{
		Available:             true,
		Active:                active,
		HasConsoleUser:        r.hasUser,
		ExportUser:            exportUser,
		HasCGSession:          r.hasCGSession,
		HasOnConsole:          r.hasOnConsole,
		OnConsole:             r.onConsole,
		HasLoginDone:          r.hasLoginDone,
		LoginDone:             r.loginDone,
		HasSessionUID:         r.hasSessionUID,
		SessionMatchesConsole: matchesConsole,
	}
	// Populate identity fields ONLY when explicitly opted in so JSON/table/Prometheus
	// never leak usernames or UIDs when --gui-export-user=false.
	if exportUser {
		if r.hasUser {
			info.ConsoleUser = r.user
			info.ConsoleUID = r.uid
		}
		if r.hasSessionUID {
			info.SessionUID = r.sessionUID
		}
	}
	return info
}
