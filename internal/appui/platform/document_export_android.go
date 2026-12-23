//go:build android

package platform

/*
#include <jni.h>

static jint exportPushFrame(JNIEnv *env) {
	return (*env)->PushLocalFrame(env, 16);
}

static void exportPopFrame(JNIEnv *env) {
	(*env)->PopLocalFrame(env, NULL);
}

static void exportLaunch(JNIEnv *env, jclass cls, jmethodID method, jobject ctx, jlong id, jstring name) {
	(*env)->CallStaticVoidMethod(env, cls, method, ctx, id, name);
}

static void exportCommand(JNIEnv *env, jclass cls, jmethodID method, jlong id) {
	(*env)->CallStaticVoidMethod(env, cls, method, id);
}

static jboolean exportCopyChunk(JNIEnv *env, jbyteArray target, const jbyte *data, jsize len) {
	if (target == NULL || (*env)->GetArrayLength(env, target) < len) return JNI_FALSE;
	(*env)->SetByteArrayRegion(env, target, 0, len, data);
	if (!(*env)->ExceptionCheck(env)) return JNI_TRUE;
	(*env)->ExceptionClear(env);
	return JNI_FALSE;
}
*/
import "C"

import (
	"context"
	"unsafe"
)

const documentExportActivity = "org.julianfamily.keepassgo.DocumentExportPickerActivity"

var androidDocumentExports = documentExportBroker{
	launch: func(id int64, name string) error { return callDocumentExport("launch", id, name) },
	ack:    func(id int64) error { return callDocumentExport("ack", id, "") },
	cancel: func(id int64) {
		// Best effort: Java checks Go liveness independently until it submits
		// the writer. Submitted provider I/O holds admission until it returns.
		_ = callDocumentExport("cancel", id, "")
	},
}

// ChooseNewDocument asks Android to create a new document for a generic binary
// export. name is a suggested filename, not a path. This does not open the
// provider or write bytes. Call Write to acknowledge or Cancel to abandon.
// The context covers both selection and any subsequent write. The transport
// also times out a stalled launch (15s), selection (5m), acknowledgement
// (30s), or write and close (2m). A blocked provider retains its writer slot
// after cancellation until its I/O returns.
func ChooseNewDocument(ctx context.Context, name string) (*NewDocumentExport, error) {
	return androidDocumentExports.choose(ctx, name)
}

func callDocumentExport(command string, id int64, name string) error {
	ctx, err := androidAppContext()
	if err != nil {
		return err
	}
	gioRunInJVM(gioJavaVM(), func(env *C.JNIEnv) {
		if C.exportPushFrame(env) != 0 {
			err = androidJNIError(env, "allocate Android export call frame")
			if err == nil {
				err = ErrDocumentExportLaunch
			}
			return
		}
		defer C.exportPopFrame(env)
		var cls C.jclass
		cls, err = androidLoadClass(env, ctx, documentExportActivity)
		if err != nil {
			return
		}
		if command == "launch" {
			var method C.jmethodID
			method, err = androidStaticMethod(env, cls, command, "(Landroid/content/Context;JLjava/lang/String;)V")
			if err != nil {
				return
			}
			title := androidJavaString(env, name)
			if err = androidJNIError(env, "allocate Android export title"); err != nil {
				return
			}
			C.exportLaunch(env, cls, method, ctx, C.jlong(id), title)
		} else {
			var method C.jmethodID
			method, err = androidStaticMethod(env, cls, command, "(J)V")
			if err != nil {
				return
			}
			C.exportCommand(env, cls, method, C.jlong(id))
		}
		err = androidJNIError(env, "dispatch Android export")
	})
	return err
}

//export Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativeLaunchActive
func Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativeLaunchActive(env *C.JNIEnv, class C.jclass, id C.jlong) C.jboolean {
	b := &androidDocumentExports
	b.mu.Lock()
	defer b.mu.Unlock()
	return exportJBool(b.inPhase(int64(id), exportLaunching) != nil)
}

//export Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativeRequestActive
func Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativeRequestActive(env *C.JNIEnv, class C.jclass, id C.jlong) C.jboolean {
	return exportJBool(androidDocumentExports.requestActive(int64(id)))
}

//export Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativePickerStarting
func Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativePickerStarting(env *C.JNIEnv, class C.jclass, id C.jlong) C.jboolean {
	return exportJBool(androidDocumentExports.pickerStarting(int64(id)))
}

//export Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativePickerReady
func Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativePickerReady(env *C.JNIEnv, class C.jclass, id C.jlong) C.jboolean {
	return exportJBool(androidDocumentExports.pickerReady(int64(id)))
}

//export Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativeProviderActive
func Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativeProviderActive(env *C.JNIEnv, class C.jclass, id C.jlong) C.jboolean {
	return exportJBool(androidDocumentExports.providerActive(int64(id)))
}

//export Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativeChunk
func Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativeChunk(env *C.JNIEnv, class C.jclass, id C.jlong, target C.jbyteArray) C.jint {
	return C.jint(androidDocumentExports.chunk(int64(id), func(chunk []byte) bool {
		return C.exportCopyChunk(env, target, (*C.jbyte)(unsafe.Pointer(&chunk[0])), C.jsize(len(chunk))) != 0
	}))
}

//export Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativeReport
func Java_org_julianfamily_keepassgo_DocumentExportPickerActivity_nativeReport(env *C.JNIEnv, class C.jclass, id C.jlong, report C.jint) {
	if report >= C.jint(exportReportBusy) && report <= C.jint(exportReportClosed) {
		androidDocumentExports.report(int64(id), documentExportReport(report))
	}
}

func exportJBool(value bool) C.jboolean {
	if value {
		return 1
	}
	return 0
}
