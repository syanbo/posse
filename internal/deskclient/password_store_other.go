//go:build !darwin

package deskclient

// DefaultPasswordStore 在非 macOS 平台上返回空实现。
func DefaultPasswordStore(string) PasswordStore {
	return noopPasswordStore{}
}
