//go:build !darwin

package iossim

func (s *Session) TypeTextFast(string) (bool, error) {
	return false, ErrUnavailable
}
