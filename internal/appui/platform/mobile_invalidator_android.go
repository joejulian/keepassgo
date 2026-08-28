//go:build android

package platform

/*
#include <jni.h>
*/
import "C"

//export Java_org_julianfamily_keepassgo_MobileSessionBridge_nativeRequestFrame
func Java_org_julianfamily_keepassgo_MobileSessionBridge_nativeRequestFrame(jniEnv *C.JNIEnv, javaClass C.jclass) {
	notifyMobileSessionInvalidator()
}
