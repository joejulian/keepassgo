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

//export Java_org_julianfamily_keepassgo_SharedVaultImportActivity_nativeInboxChanged
func Java_org_julianfamily_keepassgo_SharedVaultImportActivity_nativeInboxChanged(jniEnv *C.JNIEnv, javaClass C.jclass) {
	sharedVaultInboxRevision.Add(1)
	notifyMobileSessionInvalidator()
}
