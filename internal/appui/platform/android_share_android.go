//go:build android

package platform

/*
#cgo CFLAGS: -Werror
#cgo LDFLAGS: -landroid

#include <jni.h>
#include <stdlib.h>

static jclass jni_GetObjectClass(JNIEnv *env, jobject obj) {
	return (*env)->GetObjectClass(env, obj);
}

static jmethodID jni_GetMethodID(JNIEnv *env, jclass clazz, const char *name, const char *sig) {
	return (*env)->GetMethodID(env, clazz, name, sig);
}

static jmethodID jni_GetStaticMethodID(JNIEnv *env, jclass clazz, const char *name, const char *sig) {
	return (*env)->GetStaticMethodID(env, clazz, name, sig);
}

static jobject jni_CallObjectMethodA(JNIEnv *env, jobject obj, jmethodID method, jvalue *args) {
	return (*env)->CallObjectMethodA(env, obj, method, args);
}

static void jni_CallStaticVoidMethodA(JNIEnv *env, jclass cls, jmethodID methodID, const jvalue *args) {
	(*env)->CallStaticVoidMethodA(env, cls, methodID, args);
}

static jboolean jni_CallStaticBooleanMethodA(JNIEnv *env, jclass cls, jmethodID methodID, const jvalue *args) {
	return (*env)->CallStaticBooleanMethodA(env, cls, methodID, args);
}

static jobject jni_CallStaticObjectMethodA(JNIEnv *env, jclass cls, jmethodID methodID, const jvalue *args) {
	return (*env)->CallStaticObjectMethodA(env, cls, methodID, args);
}

static jvalue jni_ValueObject(jobject obj) {
	jvalue value;
	value.l = obj;
	return value;
}

static jvalue jni_ValueBoolean(jboolean b) {
	jvalue value;
	value.z = b;
	return value;
}

static jthrowable jni_ExceptionOccurred(JNIEnv *env) {
	return (*env)->ExceptionOccurred(env);
}

static void jni_ExceptionClear(JNIEnv *env) {
	(*env)->ExceptionClear(env);
}

static jstring jni_NewString(JNIEnv *env, const jchar *unicodeChars, jsize len) {
	return (*env)->NewString(env, unicodeChars, len);
}

static jsize jni_GetStringLength(JNIEnv *env, jstring str) {
	return (*env)->GetStringLength(env, str);
}

static const jchar *jni_GetStringChars(JNIEnv *env, jstring str) {
	return (*env)->GetStringChars(env, str, NULL);
}

static void jni_ReleaseStringChars(JNIEnv *env, jstring str, const jchar *chars) {
	(*env)->ReleaseStringChars(env, str, chars);
}

static int jni_IsNull(jobject obj) {
	return obj == NULL;
}
*/
import "C"

import (
	"fmt"
	"strings"
	"unicode/utf16"
	"unsafe"

	"gioui.org/app"
	_ "unsafe"
)

type androidVaultSharer struct{}

// MobileSession bridges the Go UI to Android's foreground-service and
// biometric session support.
type MobileSession struct{}

//go:linkname gioJavaVM gioui.org/app.javaVM
func gioJavaVM() *C.JavaVM

//go:linkname gioRunInJVM gioui.org/app.runInJVM
func gioRunInJVM(jvm *C.JavaVM, f func(env *C.JNIEnv))

func NewVaultSharer(goos string) VaultSharer {
	return androidVaultSharer{}
}

func NewMobileSession(goos string) *MobileSession {
	return &MobileSession{}
}

func (*MobileSession) Start(token string) error {
	return androidMobileContextStringCall("startSession", token)
}

func (*MobileSession) NoteActivity() error {
	return androidMobileContextVoidCall("noteActivity")
}

func (*MobileSession) ConsumeLockRequest() (bool, error) {
	return androidMobileStaticBoolCall("consumeLockRequest", "()Z", nil)
}

func (*MobileSession) ConsumeActivityRequest() (bool, error) {
	return androidMobileStaticBoolCall("consumeActivityRequest", "()Z", nil)
}

func (*MobileSession) ConsumeAutofillAssociation() (string, error) {
	return androidMobileStaticStringCall("consumeAutofillAssociation")
}

func (*MobileSession) CompleteAutofillAssociation(message string) error {
	return androidMobileContextStringCall("completeAutofillAssociation", message)
}

func (*MobileSession) CompleteAutofillUnlock() error {
	return androidMobileContextVoidCall("completeAutofillUnlock")
}

func (*MobileSession) SetLocked(locked bool) error {
	ctx, err := androidAppContext()
	if err != nil {
		return err
	}
	var callErr error
	gioRunInJVM(gioJavaVM(), func(env *C.JNIEnv) {
		cls, err := androidLoadClass(env, ctx, "org.julianfamily.keepassgo.MobileSessionBridge")
		if err != nil {
			callErr = err
			return
		}
		method, err := androidStaticMethod(env, cls, "setLocked", "(Landroid/content/Context;Z)V")
		if err != nil {
			callErr = err
			return
		}
		args := [2]C.jvalue{C.jni_ValueObject(ctx), C.jni_ValueBoolean(C.jboolean(0))}
		if locked {
			args[1] = C.jni_ValueBoolean(C.jboolean(1))
		}
		C.jni_CallStaticVoidMethodA(env, cls, method, &args[0])
		callErr = androidJNIError(env, "set mobile session lock state")
	})
	return callErr
}

func (*MobileSession) Stop() error {
	return androidMobileContextVoidCall("stopSession")
}

func (*MobileSession) BiometricAvailable() (bool, error) {
	ctx, err := androidAppContext()
	if err != nil {
		return false, err
	}
	args := [1]C.jvalue{C.jni_ValueObject(ctx)}
	return androidMobileStaticBoolCall("biometricAvailable", "(Landroid/content/Context;)Z", &args[0])
}

func (*MobileSession) RequestBiometricUnlock() error {
	return androidMobileContextVoidCall("requestBiometricUnlock")
}

func (*MobileSession) ConsumeBiometricToken() (string, error) {
	return androidMobileStaticStringCall("consumeBiometricToken")
}

func (*MobileSession) ConsumeBiometricError() (string, error) {
	return androidMobileStaticStringCall("consumeBiometricError")
}

func (*MobileSession) BiometricPending() (bool, error) {
	return androidMobileStaticBoolCall("biometricPending", "()Z", nil)
}

func (*MobileSession) PasskeyAvailable() (bool, error) {
	ctx, err := androidAppContext()
	if err != nil {
		return false, err
	}
	args := [1]C.jvalue{C.jni_ValueObject(ctx)}
	return androidStaticBoolCall(
		"org.julianfamily.keepassgo.PasskeyBridge",
		"available",
		"(Landroid/content/Context;)Z",
		&args[0],
		"check Android passkey availability",
	)
}

func (*MobileSession) RequestPasskeyCreate(requestJSON string) error {
	return androidContextStringCall(
		"org.julianfamily.keepassgo.PasskeyBridge",
		"requestCreate",
		requestJSON,
		"create Android passkey",
	)
}

func (*MobileSession) RequestPasskeyGet(requestJSON string) error {
	return androidContextStringCall(
		"org.julianfamily.keepassgo.PasskeyBridge",
		"requestGet",
		requestJSON,
		"get Android passkey",
	)
}

func (*MobileSession) ConsumePasskeyResult() (string, error) {
	return androidStaticStringCall(
		"org.julianfamily.keepassgo.PasskeyBridge",
		"consumeResult",
		"consume Android passkey result",
	)
}

func (*MobileSession) ConsumePasskeyError() (string, error) {
	return androidStaticStringCall(
		"org.julianfamily.keepassgo.PasskeyBridge",
		"consumeError",
		"consume Android passkey error",
	)
}

func (*MobileSession) PasskeyPending() (bool, error) {
	return androidStaticBoolCall(
		"org.julianfamily.keepassgo.PasskeyBridge",
		"pending",
		"()Z",
		nil,
		"check Android passkey request",
	)
}

func (androidVaultSharer) ShareVault(path, title string) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("vault path is required")
	}
	ctx := C.jobject(unsafe.Pointer(app.AppContext()))
	if C.jni_IsNull(ctx) != 0 {
		return fmt.Errorf("android app context is not available")
	}
	var callErr error
	gioRunInJVM(gioJavaVM(), func(env *C.JNIEnv) {
		sharerClass, err := androidLoadClass(env, ctx, "org.julianfamily.keepassgo.AndroidShare")
		if err != nil {
			callErr = err
			return
		}
		methodName := cString("shareVault")
		defer C.free(unsafe.Pointer(methodName))
		methodSig := cString("(Landroid/content/Context;Ljava/lang/String;Ljava/lang/String;)V")
		defer C.free(unsafe.Pointer(methodSig))
		method := C.jni_GetStaticMethodID(env, sharerClass, methodName, methodSig)
		if method == nil {
			callErr = androidJNIError(env, "resolve shareVault method")
			if callErr == nil {
				callErr = fmt.Errorf("resolve shareVault method")
			}
			return
		}

		jPath := androidJavaString(env, path)
		jTitle := androidJavaString(env, title)
		args := [3]C.jvalue{}
		args[0] = C.jni_ValueObject(ctx)
		args[1] = C.jni_ValueObject(C.jobject(jPath))
		args[2] = C.jni_ValueObject(C.jobject(jTitle))
		C.jni_CallStaticVoidMethodA(env, sharerClass, method, &args[0])
		callErr = androidJNIError(env, "share vault")
	})
	return callErr
}

func androidLoadClass(env *C.JNIEnv, ctx C.jobject, name string) (C.jclass, error) {
	var zeroClass C.jclass
	contextClass := C.jni_GetObjectClass(env, ctx)
	getClassLoaderName := cString("getClassLoader")
	defer C.free(unsafe.Pointer(getClassLoaderName))
	getClassLoaderSig := cString("()Ljava/lang/ClassLoader;")
	defer C.free(unsafe.Pointer(getClassLoaderSig))
	getClassLoader := C.jni_GetMethodID(env, contextClass, getClassLoaderName, getClassLoaderSig)
	if getClassLoader == nil {
		if err := androidJNIError(env, "resolve getClassLoader"); err != nil {
			return zeroClass, err
		}
		return zeroClass, fmt.Errorf("resolve getClassLoader")
	}
	classLoader := C.jni_CallObjectMethodA(env, ctx, getClassLoader, nil)
	if err := androidJNIError(env, "load class loader"); err != nil {
		return zeroClass, err
	}
	if C.jni_IsNull(classLoader) != 0 {
		return zeroClass, fmt.Errorf("android class loader is nil")
	}

	classLoaderClass := C.jni_GetObjectClass(env, classLoader)
	loadClassName := cString("loadClass")
	defer C.free(unsafe.Pointer(loadClassName))
	loadClassSig := cString("(Ljava/lang/String;)Ljava/lang/Class;")
	defer C.free(unsafe.Pointer(loadClassSig))
	loadClass := C.jni_GetMethodID(env, classLoaderClass, loadClassName, loadClassSig)
	if loadClass == nil {
		if err := androidJNIError(env, "resolve loadClass"); err != nil {
			return zeroClass, err
		}
		return zeroClass, fmt.Errorf("resolve loadClass")
	}

	jClassName := androidJavaString(env, name)
	args := [1]C.jvalue{}
	args[0] = C.jni_ValueObject(C.jobject(jClassName))
	loaded := C.jni_CallObjectMethodA(env, classLoader, loadClass, &args[0])
	if err := androidJNIError(env, "load Android class "+name); err != nil {
		return zeroClass, err
	}
	if C.jni_IsNull(loaded) != 0 {
		return zeroClass, fmt.Errorf("load Android class %q returned nil", name)
	}
	return C.jclass(loaded), nil
}

func androidAppContext() (C.jobject, error) {
	ctx := C.jobject(unsafe.Pointer(app.AppContext()))
	if C.jni_IsNull(ctx) != 0 {
		var zeroContext C.jobject
		return zeroContext, fmt.Errorf("android app context is not available")
	}
	return ctx, nil
}

func androidStaticMethod(env *C.JNIEnv, cls C.jclass, name, signature string) (C.jmethodID, error) {
	methodName := cString(name)
	defer C.free(unsafe.Pointer(methodName))
	methodSig := cString(signature)
	defer C.free(unsafe.Pointer(methodSig))
	method := C.jni_GetStaticMethodID(env, cls, methodName, methodSig)
	if method != nil {
		return method, nil
	}
	if err := androidJNIError(env, "resolve "+name+" method"); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("resolve %s method", name)
}

func androidMobileContextVoidCall(name string) error {
	return androidContextVoidCall(
		"org.julianfamily.keepassgo.MobileSessionBridge",
		name,
		name+" mobile session",
	)
}

func androidContextVoidCall(className, name, action string) error {
	ctx, err := androidAppContext()
	if err != nil {
		return err
	}
	var callErr error
	gioRunInJVM(gioJavaVM(), func(env *C.JNIEnv) {
		cls, err := androidLoadClass(env, ctx, className)
		if err != nil {
			callErr = err
			return
		}
		method, err := androidStaticMethod(env, cls, name, "(Landroid/content/Context;)V")
		if err != nil {
			callErr = err
			return
		}
		args := [1]C.jvalue{C.jni_ValueObject(ctx)}
		C.jni_CallStaticVoidMethodA(env, cls, method, &args[0])
		callErr = androidJNIError(env, action)
	})
	return callErr
}

func androidMobileContextStringCall(name, value string) error {
	return androidContextStringCall(
		"org.julianfamily.keepassgo.MobileSessionBridge",
		name,
		value,
		name+" mobile session",
	)
}

func androidContextStringCall(className, name, value, action string) error {
	ctx, err := androidAppContext()
	if err != nil {
		return err
	}
	var callErr error
	gioRunInJVM(gioJavaVM(), func(env *C.JNIEnv) {
		cls, err := androidLoadClass(env, ctx, className)
		if err != nil {
			callErr = err
			return
		}
		method, err := androidStaticMethod(env, cls, name, "(Landroid/content/Context;Ljava/lang/String;)V")
		if err != nil {
			callErr = err
			return
		}
		jValue := androidJavaString(env, value)
		args := [2]C.jvalue{C.jni_ValueObject(ctx), C.jni_ValueObject(C.jobject(jValue))}
		C.jni_CallStaticVoidMethodA(env, cls, method, &args[0])
		callErr = androidJNIError(env, action)
	})
	return callErr
}

func androidMobileStaticBoolCall(name, signature string, args *C.jvalue) (bool, error) {
	return androidStaticBoolCall(
		"org.julianfamily.keepassgo.MobileSessionBridge",
		name,
		signature,
		args,
		name+" mobile session",
	)
}

func androidStaticBoolCall(className, name, signature string, args *C.jvalue, action string) (bool, error) {
	ctx, err := androidAppContext()
	if err != nil {
		return false, err
	}
	var (
		result  bool
		callErr error
	)
	gioRunInJVM(gioJavaVM(), func(env *C.JNIEnv) {
		cls, err := androidLoadClass(env, ctx, className)
		if err != nil {
			callErr = err
			return
		}
		method, err := androidStaticMethod(env, cls, name, signature)
		if err != nil {
			callErr = err
			return
		}
		result = C.jni_CallStaticBooleanMethodA(env, cls, method, args) != 0
		callErr = androidJNIError(env, action)
	})
	return result, callErr
}

func androidMobileStaticStringCall(name string) (string, error) {
	return androidStaticStringCall(
		"org.julianfamily.keepassgo.MobileSessionBridge",
		name,
		name+" mobile session",
	)
}

func androidStaticStringCall(className, name, action string) (string, error) {
	ctx, err := androidAppContext()
	if err != nil {
		return "", err
	}
	var (
		result  string
		callErr error
	)
	gioRunInJVM(gioJavaVM(), func(env *C.JNIEnv) {
		cls, err := androidLoadClass(env, ctx, className)
		if err != nil {
			callErr = err
			return
		}
		method, err := androidStaticMethod(env, cls, name, "()Ljava/lang/String;")
		if err != nil {
			callErr = err
			return
		}
		obj := C.jni_CallStaticObjectMethodA(env, cls, method, nil)
		if err := androidJNIError(env, action); err != nil {
			callErr = err
			return
		}
		if C.jni_IsNull(obj) != 0 {
			return
		}
		jstr := C.jstring(obj)
		length := C.jni_GetStringLength(env, jstr)
		chars := C.jni_GetStringChars(env, jstr)
		if chars == nil {
			callErr = androidJNIError(env, "read "+name+" result")
			return
		}
		defer C.jni_ReleaseStringChars(env, jstr, chars)
		encoded := unsafe.Slice((*uint16)(unsafe.Pointer(chars)), int(length))
		result = string(utf16.Decode(encoded))
	})
	return result, callErr
}

func androidJNIError(env *C.JNIEnv, action string) error {
	if thr := C.jni_ExceptionOccurred(env); C.jni_IsNull(C.jobject(thr)) == 0 {
		C.jni_ExceptionClear(env)
		return fmt.Errorf("%s: Java exception", action)
	}
	return nil
}

func androidJavaString(env *C.JNIEnv, s string) C.jstring {
	chars := utf16.Encode([]rune(s))
	if len(chars) == 0 {
		return C.jni_NewString(env, nil, 0)
	}
	return C.jni_NewString(env, (*C.jchar)(unsafe.Pointer(unsafe.SliceData(chars))), C.jsize(len(chars)))
}

func cString(value string) *C.char {
	return C.CString(value)
}
