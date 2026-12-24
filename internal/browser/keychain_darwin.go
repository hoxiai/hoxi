//go:build darwin && cgo

package browser

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>

// Chromium's Mac Safe Storage uses the user's file-based default keychain.
// These legacy APIs expose its status without looking up any password item,
// trying to unlock it, or changing the process-wide interaction policy.
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
static int hoxiBrowserKeychainStatus(void) {
    SecKeychainRef keychain = NULL;
    OSStatus result = SecKeychainCopyDomainDefault(kSecPreferencesDomainUser, &keychain);
    if (result != errSecSuccess || !keychain) return -1;
    SecKeychainStatus status = 0;
    result = SecKeychainGetStatus(keychain, &status);
    CFRelease(keychain);
    if (result != errSecSuccess) return -1;
    if (!(status & kSecUnlockStateStatus)) return 0;
    return (status & kSecReadPermStatus) && (status & kSecWritePermStatus) ? 1 : -1;
}
#pragma clang diagnostic pop
*/
import "C"

func probeDefaultKeychain() error {
	switch C.hoxiBrowserKeychainStatus() {
	case 1:
		return nil
	case 0:
		return errKeychainLocked
	default:
		return errKeychainUnavailable
	}
}
