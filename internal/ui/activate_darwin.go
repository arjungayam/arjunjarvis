package ui

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Cocoa
#import <Cocoa/Cocoa.h>

// The app bundle is menu-bar only (LSUIElement), so a window would open
// behind whatever is in front and have no Dock icon. While the settings
// window is open this process becomes a regular app and comes forward.
static void activateApp(void) {
	[NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
	[NSApp activateIgnoringOtherApps:YES];
}
*/
import "C"

func activate() { C.activateApp() }
