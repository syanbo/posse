package deskclient

// PasswordStore 按远端主机键安全存取锁屏登录密码（macOS 落地系统钥匙串，其它平台为空实现）。
type PasswordStore interface {
	Has(key string) bool
	Read(key string) (string, bool)
	Save(key, password string) bool
	Forget(key string)
}

type noopPasswordStore struct{}

func (noopPasswordStore) Has(string) bool            { return false }
func (noopPasswordStore) Read(string) (string, bool) { return "", false }
func (noopPasswordStore) Save(string, string) bool   { return false }
func (noopPasswordStore) Forget(string)              {}
