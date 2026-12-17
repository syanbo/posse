//go:build darwin

package deskclient

import (
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	errSecSuccess      int32  = 0
	errSecItemNotFound int32  = -25300
	cfStringUTF8       uint32 = 0x08000100
)

type keychainAPI struct {
	once sync.Once
	err  error

	cfRelease      func(uintptr)
	cfDictCreate   func(uintptr, int, uintptr, uintptr) uintptr
	cfDictSet      func(uintptr, uintptr, uintptr)
	cfStrBytes     func(uintptr, unsafe.Pointer, int, uint32, bool) uintptr
	cfDataCreate   func(uintptr, unsafe.Pointer, int) uintptr
	cfDataBytePtr  func(uintptr) uintptr
	cfDataLength   func(uintptr) int
	memcpy         func(unsafe.Pointer, uintptr, uintptr) uintptr
	cfTrue         uintptr
	cfKeyCallbacks uintptr
	cfValCallbacks uintptr

	secCopyMatching func(uintptr, *uintptr) int32
	secAdd          func(uintptr, *uintptr) int32
	secUpdate       func(uintptr, uintptr) int32
	secDelete       func(uintptr) int32

	kSecClass            uintptr
	kSecClassGenericPwd  uintptr
	kSecAttrService      uintptr
	kSecAttrAccount      uintptr
	kSecAttrAccessible   uintptr
	kSecAttrWhenUnlocked uintptr
	kSecValueData        uintptr
	kSecReturnData       uintptr
	kSecReturnAttributes uintptr
	kSecMatchLimit       uintptr
	kSecMatchLimitOne    uintptr
}

var kcAPI keychainAPI

func (a *keychainAPI) load() error {
	a.once.Do(func() {
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}
		sec, err := purego.Dlopen("/System/Library/Frameworks/Security.framework/Security", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}
		sysLib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}

		reg := func(dst any, lib uintptr, name string) {
			if a.err != nil {
				return
			}
			sym, e := purego.Dlsym(lib, name)
			if e != nil {
				a.err = e
				return
			}
			purego.RegisterFunc(dst, sym)
		}
		cfSym := func(lib uintptr, name string) uintptr {
			if a.err != nil {
				return 0
			}
			sym, e := purego.Dlsym(lib, name)
			if e != nil {
				a.err = e
				return 0
			}
			return readWord(sym)
		}
		rawSym := func(lib uintptr, name string) uintptr {
			if a.err != nil {
				return 0
			}
			sym, e := purego.Dlsym(lib, name)
			if e != nil {
				a.err = e
				return 0
			}
			return sym
		}

		reg(&a.cfRelease, cf, "CFRelease")
		reg(&a.cfDictCreate, cf, "CFDictionaryCreateMutable")
		reg(&a.cfDictSet, cf, "CFDictionarySetValue")
		reg(&a.cfStrBytes, cf, "CFStringCreateWithBytes")
		reg(&a.cfDataCreate, cf, "CFDataCreate")
		reg(&a.cfDataBytePtr, cf, "CFDataGetBytePtr")
		reg(&a.cfDataLength, cf, "CFDataGetLength")
		reg(&a.memcpy, sysLib, "memcpy")
		a.cfTrue = cfSym(cf, "kCFBooleanTrue")
		a.cfKeyCallbacks = rawSym(cf, "kCFTypeDictionaryKeyCallBacks")
		a.cfValCallbacks = rawSym(cf, "kCFTypeDictionaryValueCallBacks")

		reg(&a.secCopyMatching, sec, "SecItemCopyMatching")
		reg(&a.secAdd, sec, "SecItemAdd")
		reg(&a.secUpdate, sec, "SecItemUpdate")
		reg(&a.secDelete, sec, "SecItemDelete")

		a.kSecClass = cfSym(sec, "kSecClass")
		a.kSecClassGenericPwd = cfSym(sec, "kSecClassGenericPassword")
		a.kSecAttrService = cfSym(sec, "kSecAttrService")
		a.kSecAttrAccount = cfSym(sec, "kSecAttrAccount")
		a.kSecAttrAccessible = cfSym(sec, "kSecAttrAccessible")
		a.kSecAttrWhenUnlocked = cfSym(sec, "kSecAttrAccessibleWhenUnlockedThisDeviceOnly")
		a.kSecValueData = cfSym(sec, "kSecValueData")
		a.kSecReturnData = cfSym(sec, "kSecReturnData")
		a.kSecReturnAttributes = cfSym(sec, "kSecReturnAttributes")
		a.kSecMatchLimit = cfSym(sec, "kSecMatchLimit")
		a.kSecMatchLimitOne = cfSym(sec, "kSecMatchLimitOne")
	})
	return a.err
}

func (a *keychainAPI) newCFString(s string) uintptr {
	if len(s) == 0 {
		return a.cfStrBytes(0, nil, 0, cfStringUTF8, false)
	}
	b := []byte(s)
	ref := a.cfStrBytes(0, unsafe.Pointer(&b[0]), len(b), cfStringUTF8, false)
	clear(b)
	return ref
}

func (a *keychainAPI) newCFData(b []byte) uintptr {
	if len(b) == 0 {
		return a.cfDataCreate(0, nil, 0)
	}
	return a.cfDataCreate(0, unsafe.Pointer(&b[0]), len(b))
}

func (a *keychainAPI) baseQuery(service, account string) (dict, cfSvc, cfAcc uintptr) {
	dict = a.cfDictCreate(0, 0, a.cfKeyCallbacks, a.cfValCallbacks)
	cfSvc = a.newCFString(service)
	cfAcc = a.newCFString(account)
	a.cfDictSet(dict, a.kSecClass, a.kSecClassGenericPwd)
	a.cfDictSet(dict, a.kSecAttrService, cfSvc)
	a.cfDictSet(dict, a.kSecAttrAccount, cfAcc)
	return dict, cfSvc, cfAcc
}

func (a *keychainAPI) release(refs ...uintptr) {
	for _, r := range refs {
		if r != 0 {
			a.cfRelease(r)
		}
	}
}

type keychainPasswordStore struct {
	service string
}

// DefaultPasswordStore 返回 macOS 钥匙串密码存储，按 service 隔离（例如正式版与 Dev 包分开）。
func DefaultPasswordStore(service string) PasswordStore {
	if service == "" {
		service = "com.dengbo.posse.desk-password"
	}
	return &keychainPasswordStore{service: service}
}

// Has 仅查属性不读密文，避免在展示锁屏状态时触发钥匙串解密授权弹窗。
func (s *keychainPasswordStore) Has(key string) bool {
	if key == "" || kcAPI.load() != nil {
		return false
	}
	q, cfSvc, cfAcc := kcAPI.baseQuery(s.service, key)
	defer kcAPI.release(q, cfSvc, cfAcc)
	kcAPI.cfDictSet(q, kcAPI.kSecReturnAttributes, kcAPI.cfTrue)
	kcAPI.cfDictSet(q, kcAPI.kSecMatchLimit, kcAPI.kSecMatchLimitOne)

	var out uintptr
	status := kcAPI.secCopyMatching(q, &out)
	kcAPI.release(out)
	return status == errSecSuccess
}

func (s *keychainPasswordStore) Read(key string) (string, bool) {
	if key == "" || kcAPI.load() != nil {
		return "", false
	}
	q, cfSvc, cfAcc := kcAPI.baseQuery(s.service, key)
	defer kcAPI.release(q, cfSvc, cfAcc)
	kcAPI.cfDictSet(q, kcAPI.kSecReturnData, kcAPI.cfTrue)
	kcAPI.cfDictSet(q, kcAPI.kSecMatchLimit, kcAPI.kSecMatchLimitOne)

	var out uintptr
	status := kcAPI.secCopyMatching(q, &out)
	defer kcAPI.release(out)
	if status != errSecSuccess || out == 0 {
		return "", false
	}
	n := kcAPI.cfDataLength(out)
	if n <= 0 {
		return "", false
	}
	ptr := kcAPI.cfDataBytePtr(out)
	if ptr == 0 {
		return "", false
	}
	// 复制到 Go 内存并清理临时切片后再返回
	buf := make([]byte, n)
	kcAPI.memcpy(unsafe.Pointer(&buf[0]), ptr, uintptr(n))
	pw := string(buf)
	clear(buf)
	return pw, true
}

// Save 优先 SecItemUpdate 保留原条目与 ACL，避免先删后加在写失败时丢掉旧密码。
func (s *keychainPasswordStore) Save(key, password string) bool {
	if key == "" || password == "" || kcAPI.load() != nil {
		return false
	}
	raw := []byte(password)
	cfData := kcAPI.newCFData(raw)
	clear(raw)
	defer kcAPI.release(cfData)

	q, cfSvc, cfAcc := kcAPI.baseQuery(s.service, key)
	defer kcAPI.release(q, cfSvc, cfAcc)

	upd := kcAPI.cfDictCreate(0, 0, kcAPI.cfKeyCallbacks, kcAPI.cfValCallbacks)
	defer kcAPI.release(upd)
	kcAPI.cfDictSet(upd, kcAPI.kSecValueData, cfData)
	kcAPI.cfDictSet(upd, kcAPI.kSecAttrAccessible, kcAPI.kSecAttrWhenUnlocked)

	status := kcAPI.secUpdate(q, upd)
	if status == errSecSuccess {
		return true
	}
	if status != errSecItemNotFound {
		return false
	}

	kcAPI.cfDictSet(q, kcAPI.kSecValueData, cfData)
	kcAPI.cfDictSet(q, kcAPI.kSecAttrAccessible, kcAPI.kSecAttrWhenUnlocked)
	return kcAPI.secAdd(q, nil) == errSecSuccess
}

func (s *keychainPasswordStore) Forget(key string) {
	if key == "" || kcAPI.load() != nil {
		return
	}
	q, cfSvc, cfAcc := kcAPI.baseQuery(s.service, key)
	defer kcAPI.release(q, cfSvc, cfAcc)
	_ = kcAPI.secDelete(q)
}
