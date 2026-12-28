//go:build windows

package main

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	combase                  = windows.NewLazySystemDLL("combase.dll")
	procRoInitialize         = combase.NewProc("RoInitialize")
	procRoUninitialize       = combase.NewProc("RoUninitialize")
	procRoActivateInstance   = combase.NewProc("RoActivateInstance")
	procRoGetActivationFact  = combase.NewProc("RoGetActivationFactory")
	procWindowsCreateString  = combase.NewProc("WindowsCreateString")
	procWindowsDeleteString  = combase.NewProc("WindowsDeleteString")
)

var (
	iidIXmlDocumentIO                 = windows.GUID{Data1: 0x6CD0E74E, Data2: 0xEE65, Data3: 0x4489, Data4: [8]byte{0x9E, 0xBF, 0xCA, 0x43, 0xE8, 0x7B, 0xA6, 0x37}}
	iidIToastNotificationManagerStats = windows.GUID{Data1: 0x50AC103F, Data2: 0xD235, Data3: 0x4598, Data4: [8]byte{0xBB, 0xEF, 0x98, 0xFE, 0x4D, 0x1A, 0x3A, 0xD4}}
	iidIToastNotificationFactory      = windows.GUID{Data1: 0x04124B20, Data2: 0x82C6, Data3: 0x4229, Data4: [8]byte{0xB1, 0x09, 0xFD, 0x9E, 0xD4, 0x66, 0x2B, 0x53}}
)

func newHString(s string) (uintptr, error) {
	u16, err := windows.UTF16FromString(s)
	if err != nil {
		return 0, err
	}
	var hs uintptr
	// UTF16FromString 含结尾 NUL，HSTRING 长度不含结尾 NUL
	hr, _, _ := procWindowsCreateString.Call(
		uintptr(unsafe.Pointer(&u16[0])),
		uintptr(len(u16)-1),
		uintptr(unsafe.Pointer(&hs)),
	)
	if int32(hr) < 0 {
		return 0, fmt.Errorf("WindowsCreateString failed: 0x%08X", uint32(hr))
	}
	return hs, nil
}

func deleteHString(hs uintptr) {
	if hs != 0 {
		_, _, _ = procWindowsDeleteString.Call(hs)
	}
}

func comMethod(obj uintptr, index int) uintptr {
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	return *(*uintptr)(unsafe.Pointer(vtbl + uintptr(index)*unsafe.Sizeof(uintptr(0))))
}

func comRelease(obj uintptr) {
	if obj != 0 {
		_, _, _ = syscall.SyscallN(comMethod(obj, 2), obj)
	}
}

func comQueryInterface(obj uintptr, iid *windows.GUID) (uintptr, error) {
	var out uintptr
	hr, _, _ := syscall.SyscallN(comMethod(obj, 0), obj, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if int32(hr) < 0 {
		return 0, fmt.Errorf("QueryInterface failed: 0x%08X", uint32(hr))
	}
	return out, nil
}

// showToastNative 通过 Windows 原生 WinRT COM API 弹出 Toast，无需拉起 powershell.exe。
func showToastNative(appUserModelID, xml string) error {
	// 1 = RO_INIT_MULTITHREADED
	hr, _, _ := procRoInitialize.Call(1)
	const rpcEChangedMode = 0x80010106
	shouldUninit := hr == 0 || hr == 1
	if int32(hr) < 0 && uint32(hr) != rpcEChangedMode {
		return fmt.Errorf("RoInitialize failed: 0x%08X", uint32(hr))
	}
	if shouldUninit {
		defer procRoUninitialize.Call()
	}

	// 1. 创建 Windows.Data.Xml.Dom.XmlDocument 并加载 Toast XML
	clsXML, err := newHString("Windows.Data.Xml.Dom.XmlDocument")
	if err != nil {
		return err
	}
	defer deleteHString(clsXML)

	var xmlDoc uintptr
	hr, _, _ = procRoActivateInstance.Call(clsXML, uintptr(unsafe.Pointer(&xmlDoc)))
	if int32(hr) < 0 || xmlDoc == 0 {
		return fmt.Errorf("RoActivateInstance(XmlDocument) failed: 0x%08X", uint32(hr))
	}
	defer comRelease(xmlDoc)

	xmlIO, err := comQueryInterface(xmlDoc, &iidIXmlDocumentIO)
	if err != nil {
		return err
	}
	defer comRelease(xmlIO)

	hsXML, err := newHString(xml)
	if err != nil {
		return err
	}
	defer deleteHString(hsXML)

	// IXmlDocumentIO::LoadXml (vtable index 6)
	hr, _, _ = syscall.SyscallN(comMethod(xmlIO, 6), xmlIO, hsXML)
	if int32(hr) < 0 {
		return fmt.Errorf("IXmlDocumentIO::LoadXml failed: 0x%08X", uint32(hr))
	}

	// 2. 获取 ToastNotificationManager 工厂并创建 ToastNotifier
	clsMgr, err := newHString("Windows.UI.Notifications.ToastNotificationManager")
	if err != nil {
		return err
	}
	defer deleteHString(clsMgr)

	var mgr uintptr
	hr, _, _ = procRoGetActivationFact.Call(clsMgr, uintptr(unsafe.Pointer(&iidIToastNotificationManagerStats)), uintptr(unsafe.Pointer(&mgr)))
	if int32(hr) < 0 || mgr == 0 {
		return fmt.Errorf("RoGetActivationFactory(ToastNotificationManager) failed: 0x%08X", uint32(hr))
	}
	defer comRelease(mgr)

	hsAppID, err := newHString(appUserModelID)
	if err != nil {
		return err
	}
	defer deleteHString(hsAppID)

	var notifier uintptr
	// IToastNotificationManagerStatics::CreateToastNotifierWithId (vtable index 7)
	hr, _, _ = syscall.SyscallN(comMethod(mgr, 7), mgr, hsAppID, uintptr(unsafe.Pointer(&notifier)))
	if int32(hr) < 0 || notifier == 0 {
		return fmt.Errorf("CreateToastNotifierWithId failed: 0x%08X", uint32(hr))
	}
	defer comRelease(notifier)

	// 3. 创建 ToastNotification 实例
	clsNotif, err := newHString("Windows.UI.Notifications.ToastNotification")
	if err != nil {
		return err
	}
	defer deleteHString(clsNotif)

	var factory uintptr
	hr, _, _ = procRoGetActivationFact.Call(clsNotif, uintptr(unsafe.Pointer(&iidIToastNotificationFactory)), uintptr(unsafe.Pointer(&factory)))
	if int32(hr) < 0 || factory == 0 {
		return fmt.Errorf("RoGetActivationFactory(ToastNotification) failed: 0x%08X", uint32(hr))
	}
	defer comRelease(factory)

	var toast uintptr
	// IToastNotificationFactory::CreateToastNotification (vtable index 6)
	hr, _, _ = syscall.SyscallN(comMethod(factory, 6), factory, xmlDoc, uintptr(unsafe.Pointer(&toast)))
	if int32(hr) < 0 || toast == 0 {
		return fmt.Errorf("CreateToastNotification failed: 0x%08X", uint32(hr))
	}
	defer comRelease(toast)

	// 4. IToastNotifier::Show (vtable index 6)
	hr, _, _ = syscall.SyscallN(comMethod(notifier, 6), notifier, toast)
	if int32(hr) < 0 {
		return fmt.Errorf("IToastNotifier::Show failed: 0x%08X", uint32(hr))
	}
	return nil
}
