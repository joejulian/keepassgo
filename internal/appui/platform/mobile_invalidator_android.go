//go:build android

package platform

/*
#include <jni.h>
*/
import "C"

//export Java_org_julianfamily_keepassgo_MobileSessionBridge_nativeRequestFrame
func Java_org_julianfamily_keepassgo_MobileSessionBridge_nativeRequestFrame(_ *C.JNIEnv, _ C.jclass) {
	notifyMobileSessionInvalidator()
}
