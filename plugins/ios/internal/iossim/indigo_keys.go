package iossim

// USB HID Usage Page 0x07 (Keyboard/Keypad) 常用修饰键与功能键码。
const (
	HIDKeyEnter      uint32 = 0x28
	HIDKeyEscape     uint32 = 0x29
	HIDKeyBackspace  uint32 = 0x2A
	HIDKeyTab        uint32 = 0x2B
	HIDKeySpace      uint32 = 0x2C
	HIDKeyRightArrow uint32 = 0x4F
	HIDKeyLeftArrow  uint32 = 0x50
	HIDKeyDownArrow  uint32 = 0x51
	HIDKeyUpArrow    uint32 = 0x52
	HIDKeyLeftShift  uint32 = 0xE1
	HIDKeyLeftGUI    uint32 = 0xE3 // Command
)

// LookupASCIIHID 将可打印 ASCII 字符及常用控制键映射为标准 USB HID Usage Code（Usage Page 0x07）。
// 非 ASCII（如中文/Emoji）返回 ok=false，由调用方回退到粘贴板 + Cmd+V。
func LookupASCIIHID(r rune) (usage uint32, shift bool, ok bool) {
	switch {
	case r >= 'a' && r <= 'z':
		return 0x04 + uint32(r-'a'), false, true
	case r >= 'A' && r <= 'Z':
		return 0x04 + uint32(r-'A'), true, true
	case r >= '1' && r <= '9':
		return 0x1E + uint32(r-'1'), false, true
	case r == '0':
		return 0x27, false, true
	}
	switch r {
	case '\n', '\r':
		return HIDKeyEnter, false, true
	case '\t':
		return HIDKeyTab, false, true
	case ' ':
		return HIDKeySpace, false, true
	case '-':
		return 0x2D, false, true
	case '_':
		return 0x2D, true, true
	case '=':
		return 0x2E, false, true
	case '+':
		return 0x2E, true, true
	case '[':
		return 0x2F, false, true
	case '{':
		return 0x2F, true, true
	case ']':
		return 0x30, false, true
	case '}':
		return 0x30, true, true
	case '\\':
		return 0x31, false, true
	case '|':
		return 0x31, true, true
	case ';':
		return 0x33, false, true
	case ':':
		return 0x33, true, true
	case '\'':
		return 0x34, false, true
	case '"':
		return 0x34, true, true
	case '`':
		return 0x35, false, true
	case '~':
		return 0x35, true, true
	case ',':
		return 0x36, false, true
	case '<':
		return 0x36, true, true
	case '.':
		return 0x37, false, true
	case '>':
		return 0x37, true, true
	case '/':
		return 0x38, false, true
	case '?':
		return 0x38, true, true
	case '!':
		return 0x1E, true, true
	case '@':
		return 0x1F, true, true
	case '#':
		return 0x20, true, true
	case '$':
		return 0x21, true, true
	case '%':
		return 0x22, true, true
	case '^':
		return 0x23, true, true
	case '&':
		return 0x24, true, true
	case '*':
		return 0x25, true, true
	case '(':
		return 0x26, true, true
	case ')':
		return 0x27, true, true
	default:
		return 0, false, false
	}
}

// IsFastASCIIText 报告字符串是否可全部走低延迟 USB HID 键码直发（不污染 macOS 剪贴板）。
func IsFastASCIIText(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if _, _, ok := LookupASCIIHID(r); !ok {
			return false
		}
	}
	return true
}
