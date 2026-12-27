//go:build android

package platform

/*
#include <jni.h>

static jint documentPushFrame(JNIEnv *env) {
	return (*env)->PushLocalFrame(env, 16);
}

static void documentPopFrame(JNIEnv *env) {
	(*env)->PopLocalFrame(env, NULL);
}

static void documentStart(JNIEnv *env, jclass cls, jmethodID method, jobject context, jlong id, jstring mime) {
	(*env)->CallStaticVoidMethod(env, cls, method, context, id, mime);
}

static void documentCancel(JNIEnv *env, jclass cls, jmethodID method, jlong id) {
	(*env)->CallStaticVoidMethod(env, cls, method, id);
}

static jobject documentRetain(JNIEnv *env, jobject descriptor) {
	return (*env)->NewGlobalRef(env, descriptor);
}

static int documentIsNull(jobject descriptor) { return descriptor == NULL; }

static void documentRelease(JNIEnv *env, jobject descriptor) {
	(*env)->DeleteGlobalRef(env, descriptor);
}

static void documentDescriptorCall(JNIEnv *env, jobject descriptor, int close) {
	jclass cls = (*env)->GetObjectClass(env, descriptor);
	if (cls == NULL) return;
	jmethodID method = (*env)->GetMethodID(env, cls, close ? "close" : "checkError", "()V");
	if (method != NULL) (*env)->CallVoidMethod(env, descriptor, method);
	(*env)->DeleteLocalRef(env, cls);
}

static jsize documentNameLength(JNIEnv *env, jstring name) {
	return name == NULL ? 0 : (*env)->GetStringLength(env, name);
}

static void documentReadName(JNIEnv *env, jstring name, jsize size, jchar *target) {
	(*env)->GetStringRegion(env, name, 0, size, target);
}
*/
import "C"

import (
	"context"
	"errors"
	"io"
	"os"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	documentActivity       = "org.julianfamily.keepassgo.DocumentReadPickerActivity"
	documentLaunchDeadline = 15 * time.Second
	documentPickDeadline   = 5 * time.Minute
	documentOpenDeadline   = 45 * time.Second
	documentReadIdleLimit  = 45 * time.Second
	documentReadLifetime   = 2 * time.Minute
)

var androidDocumentReads documentReadBroker
var androidDocumentReaders = make(documentReaderLane, 1)

// ChooseReadDocument opens a one-shot Android document stream. The context
// covers both the picker and the stream. The caller must close the stream
// when done, including on early exit, and enforce its own total byte limit.
// The transport bounds read time and scratch space, not total bytes. Close
// retires the stream immediately; physical release can wait on a blocked
// regular-file syscall. An occupied reader slot fails closed. The stream's
// Name method provides untrusted display metadata, never a path.
func ChooseReadDocument(ctx context.Context, options DocumentReadOptions) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	mime, err := documentMIMEType(options)
	if err != nil {
		return nil, err
	}
	if len(androidDocumentReaders) == cap(androidDocumentReaders) {
		// Recheck at handoff, but avoid asking the user to disclose a
		// document when the physical reader is already occupied.
		return nil, ErrDocumentReadBusy
	}
	id, request := androidDocumentReads.begin(ctx)
	if request == nil {
		return nil, ErrDocumentReadBusy
	}
	retireActivity := true
	defer func() {
		androidDocumentReads.release(id, request)
		if retireActivity {
			_ = callDocumentActivity(id, "")
		}
	}()
	if err := callDocumentActivity(id, mime); err != nil {
		return nil, ErrDocumentPickerLaunch
	}
	file, err := request.wait(ctx, documentLaunchDeadline, documentPickDeadline, documentOpenDeadline)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		_ = file.Close()
		return nil, err
	}
	retireActivity = false
	return file, nil
}

// A non-empty MIME type launches; the internal cancellation call sends only the ID.
func callDocumentActivity(id int64, mime string) error {
	ctx, err := androidAppContext()
	if err != nil {
		return err
	}
	gioRunInJVM(gioJavaVM(), func(env *C.JNIEnv) {
		if C.documentPushFrame(env) != 0 {
			err = androidJNIError(env, "allocate Android document call frame")
			return
		}
		defer C.documentPopFrame(env)
		var cls C.jclass
		cls, err = androidLoadClass(env, ctx, documentActivity)
		if err != nil {
			return
		}
		var method C.jmethodID
		if mime != "" {
			method, err = androidStaticMethod(env, cls, "launch", "(Landroid/content/Context;JLjava/lang/String;)V")
			if err == nil {
				jmime := androidJavaString(env, mime)
				if err = androidJNIError(env, "allocate document MIME type"); err == nil {
					C.documentStart(env, cls, method, ctx, C.jlong(id), jmime)
				}
			}
		} else {
			method, err = androidStaticMethod(env, cls, "cancel", "(J)V")
			if err == nil {
				C.documentCancel(env, cls, method, C.jlong(id))
			}
		}
		if err == nil {
			err = androidJNIError(env, "request Android document picker")
		}
	})
	return err
}

//export Java_org_julianfamily_keepassgo_DocumentReadPickerActivity_nativeProgress
func Java_org_julianfamily_keepassgo_DocumentReadPickerActivity_nativeProgress(env *C.JNIEnv, class C.jclass, id C.jlong, phase C.jint) C.jboolean {
	switch phase {
	case C.jint(documentPickerTransition), C.jint(documentProviderOpening):
		if androidDocumentReads.progress(int64(id), documentReadPhase(phase)) {
			return 1
		}
	}
	return 0
}

//export Java_org_julianfamily_keepassgo_DocumentReadPickerActivity_nativePickerActive
func Java_org_julianfamily_keepassgo_DocumentReadPickerActivity_nativePickerActive(env *C.JNIEnv, class C.jclass, id C.jlong) C.jboolean {
	if androidDocumentReads.activeInPhase(int64(id), documentPickerLaunching) {
		return 1
	}
	return 0
}

//export Java_org_julianfamily_keepassgo_DocumentReadPickerActivity_nativeProviderActive
func Java_org_julianfamily_keepassgo_DocumentReadPickerActivity_nativeProviderActive(env *C.JNIEnv, class C.jclass, id C.jlong) C.jboolean {
	if androidDocumentReads.providerActive(int64(id)) {
		return 1
	}
	return 0
}

//export Java_org_julianfamily_keepassgo_DocumentReadPickerActivity_nativeFailure
func Java_org_julianfamily_keepassgo_DocumentReadPickerActivity_nativeFailure(env *C.JNIEnv, class C.jclass, id C.jlong, failure C.jint) {
	// Values shared with DocumentReadPickerActivity. Only static errors
	// cross JNI; provider exceptions may include URI/name metadata.
	switch failure {
	case 0:
		androidDocumentReads.fail(int64(id), ErrDocumentReadCancelled)
	case 1:
		androidDocumentReads.fail(int64(id), ErrDocumentPickerLaunch)
	case 2:
		androidDocumentReads.fail(int64(id), ErrDocumentPickerResult)
	case 3:
		androidDocumentReads.fail(int64(id), ErrDocumentReadGrant)
	case 5:
		androidDocumentReads.fail(int64(id), ErrDocumentReadBusy)
	default:
		androidDocumentReads.fail(int64(id), ErrDocumentProviderOpen)
	}
}

//export Java_org_julianfamily_keepassgo_DocumentReadPickerActivity_nativeDocument
func Java_org_julianfamily_keepassgo_DocumentReadPickerActivity_nativeDocument(env *C.JNIEnv, _ C.jclass, id C.jlong, descriptor C.jobject, fd C.jint, name C.jstring) C.jboolean {
	var accepted C.jboolean
	androidDocumentReads.complete(int64(id), func(ctx context.Context) documentReadResult {
		stream, err := androidDocumentReaders.open(ctx, documentReadLifetime, documentReadIdleLimit, func() (documentReadSource, error) {
			file, pipe, err := duplicateDocumentFD(int(fd))
			if err != nil {
				return documentReadSource{}, ErrDocumentProviderOpen
			}
			// Keep the single ParcelFileDescriptor alive to check reliable
			// pipe errors at EOF. No document bytes cross JNI.
			retained := C.documentRetain(env, descriptor)
			if C.documentIsNull(retained) != 0 {
				_ = file.Close()
				_ = androidJNIError(env, "retain Android document descriptor")
				return documentReadSource{}, ErrDocumentProviderOpen
			}
			accepted = 1
			source := documentReadSource{
				file: &androidDocumentStream{file: file, pipe: pipe, descriptor: retained},
				name: documentDisplayName(env, name),
			}
			if pipe {
				source.interrupt = func() { _ = file.Close() }
			}
			return source, nil
		})
		return documentReadResult{file: stream, err: err}
	})
	return accepted // Only true transfers the Java descriptor to the Go stream.
}

func documentDisplayName(env *C.JNIEnv, name C.jstring) string {
	length := int(C.documentNameLength(env, name))
	if length <= 0 || length > 255 {
		return ""
	}
	var chars [255]uint16
	C.documentReadName(env, name, C.jsize(length), (*C.jchar)(unsafe.Pointer(&chars[0])))
	if androidJNIError(env, "read document display name") != nil {
		return ""
	}
	return string(utf16.Decode(chars[:length]))
}

type androidDocumentStream struct {
	file       *os.File
	descriptor C.jobject
	pipe       bool
}

func (d *androidDocumentStream) Read(p []byte) (int, error) {
	if d.pipe {
		if err := d.file.SetReadDeadline(time.Now().Add(documentReadIdleLimit)); err != nil {
			return 0, err
		}
	}
	n, err := d.file.Read(p)
	if err == io.EOF {
		// A document provider can signal a failure out of band on a
		// reliable pipe; an empty/truncated result is not a successful read.
		if providerErr := d.callDescriptor( /* close */ false); providerErr != nil {
			return n, providerErr
		}
	}
	return n, err
}

func (d *androidDocumentStream) Close() error {
	err := d.file.Close()
	if errors.Is(err, os.ErrClosed) {
		err = nil // The cancellation callback closed the duplicate first.
	}
	return errors.Join(err, d.callDescriptor( /* close */ true))
}

func (d *androidDocumentStream) callDescriptor(close bool) error {
	// Both operations run on the owning reader worker. The pipe interrupt
	// only ever closes the Go duplicate and never touches the JNI reference.
	descriptor := d.descriptor
	var err error
	gioRunInJVM(gioJavaVM(), func(env *C.JNIEnv) {
		if close {
			defer C.documentRelease(env, descriptor)
			C.documentDescriptorCall(env, descriptor, 1)
		} else {
			C.documentDescriptorCall(env, descriptor, 0)
		}
		err = androidJNIError(env, "access Android document descriptor")
	})
	return err
}
