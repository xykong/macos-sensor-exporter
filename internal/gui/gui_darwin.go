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
	int      on_console;
	int      login_done;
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
	// Track availability separately so unavailable Quartz flags are never emitted as false.
	CFDictionaryRef sess = CGSessionCopyCurrentDictionary();
	if (sess != NULL) {
		out->has_cg_session = 1;
		CFTypeRef b1 = CFDictionaryGetValue(sess, kCGSessionOnConsoleKey);
		CFTypeRef b2 = CFDictionaryGetValue(sess, kCGSessionLoginDoneKey);
		if (b1 != NULL && CFGetTypeID(b1) == CFBooleanGetTypeID()) {
			out->on_console = CFBooleanGetValue((CFBooleanRef)b1) ? 1 : 0;
		}
		if (b2 != NULL && CFGetTypeID(b2) == CFBooleanGetTypeID()) {
			out->login_done = CFBooleanGetValue((CFBooleanRef)b2) ? 1 : 0;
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

	user := strings.ToValidUTF8(strings.TrimSpace(C.GoString(&raw.user[0])), "?")
	active := raw.has_user != 0 && user != "" && user != "loginwindow" && user != "_mbsetupuser"

	snap.GUISession = model.GUISessionInfo{
		Available:      true,
		Active:         active,
		ConsoleUser:    user,
		ConsoleUID:     uint32(raw.uid),
		HasConsoleUser: raw.has_user != 0,
		ExportUser:     c.exportUser,
		HasCGSession:   raw.has_cg_session != 0,
		OnConsole:      raw.on_console != 0,
		LoginDone:      raw.login_done != 0,
	}
	return 0, nil
}
