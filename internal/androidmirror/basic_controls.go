package androidmirror

func (s *Session) Notifications(expand bool) error {
	if expand {
		return s.write([]byte{5})
	}
	return s.write([]byte{7})
}

func (s *Session) DisplayPower(on bool) error {
	var power byte
	if on {
		power = 1
	}
	return s.write([]byte{10, power})
}

func (s *Session) Rotate() error {
	return s.write([]byte{11})
}
