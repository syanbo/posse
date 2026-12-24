package iossim

const (
	dtuhidServiceDigitizer     = "com.apple.coredevice.feature.remote.hid.digitizer"
	dtuhidServiceVendorDefined = "com.apple.coredevice.feature.remote.hid.vendordefined"

	dtuhidMsgDigitizer     = "IndigoDigitizerEvent"
	dtuhidMsgButton        = "IndigoButtonEvent"
	dtuhidMsgKeyboard      = "IndigoKeyboardButtonEvent"
	dtuhidMsgConfigure     = "IndigoKeyboardConfigureEvent"
	dtuhidMsgVendorDefined = "IndigoVendorDefinedEvent"

	dtuhidButtonStateDown uint64 = 1
	dtuhidButtonStateUp   uint64 = 2

	dtuhidDigitizerStart    uint64 = 0
	dtuhidDigitizerPosition uint64 = 1
	dtuhidDigitizerEnd      uint64 = 2

	dtuhidConsumerUsagePage uint64 = 0x0c
)

// wireValueKind 显式锁定 DTUHID XPC 字典字段的底层类型（Phase 1 实证：整数字段误用 int64 会触发 dtuhidd 断连）。
type wireValueKind uint8

const (
	wireUint64 wireValueKind = iota + 1
	wireDouble
	wireString
	wireBool
	wireBytes
	wireDict
)

type wireField struct {
	Key   string
	Kind  wireValueKind
	U64   uint64
	F64   float64
	Str   string
	Bool  bool
	Bytes []byte
	Dict  []wireField
}

// dtuhidWireMessage 描述发往 dtuhidd 的单条 XPC 协议信封，由纯 Go 构造并由 darwin 层直译为 xpc_dictionary。
type dtuhidWireMessage struct {
	MessageType       string
	IsBarrier         bool
	FeatureIdentifier string
	Payload           []wireField
}

func dtuhidButtonUsageCode(kind ButtonKind) (uint64, error) {
	switch kind {
	case ButtonHome:
		return 0x40, nil // Consumer Menu
	case ButtonLock, ButtonSide:
		return 0x30, nil // Consumer Power
	case ButtonSiri:
		return 0xcf, nil // Consumer Voice Command
	case ButtonVolumeUp:
		return 0xe9, nil // Consumer Volume Increment
	case ButtonVolumeDown:
		return 0xea, nil // Consumer Volume Decrement
	default:
		return 0, &unsupportedDTUHIDButtonError{kind: kind}
	}
}

type unsupportedDTUHIDButtonError struct {
	kind ButtonKind
}

func (e *unsupportedDTUHIDButtonError) Error() string {
	return "unsupported dtuhid button " + string(e.kind)
}

func buildDTUHIDDigitizerWire(action TouchAction, p1 NormPoint, p2 *NormPoint) dtuhidWireMessage {
	evType := dtuhidDigitizerPosition
	switch action {
	case TouchDown:
		evType = dtuhidDigitizerStart
	case TouchUp:
		evType = dtuhidDigitizerEnd
	}
	payload := make([]wireField, 0, 5)
	payload = append(payload, wireField{
		Key:  "pointOne",
		Kind: wireDict,
		Dict: []wireField{
			{Key: "x", Kind: wireDouble, F64: p1.X},
			{Key: "y", Kind: wireDouble, F64: p1.Y},
		},
	})
	if p2 != nil {
		payload = append(payload, wireField{
			Key:  "pointTwo",
			Kind: wireDict,
			Dict: []wireField{
				{Key: "x", Kind: wireDouble, F64: p2.X},
				{Key: "y", Kind: wireDouble, F64: p2.Y},
			},
		})
	}
	payload = append(payload,
		wireField{Key: "eventType", Kind: wireUint64, U64: evType},
		wireField{Key: "edge", Kind: wireUint64, U64: 0},
		wireField{Key: "target", Kind: wireUint64, U64: 0},
	)
	return dtuhidWireMessage{
		MessageType:       dtuhidMsgDigitizer,
		IsBarrier:         false,
		FeatureIdentifier: dtuhidServiceDigitizer,
		Payload:           payload,
	}
}

func buildDTUHIDButtonWire(usageCode, state uint64) dtuhidWireMessage {
	return dtuhidWireMessage{
		MessageType:       dtuhidMsgButton,
		IsBarrier:         false,
		FeatureIdentifier: dtuhidServiceDigitizer,
		Payload: []wireField{
			{Key: "usagePage", Kind: wireUint64, U64: dtuhidConsumerUsagePage},
			{Key: "usageCode", Kind: wireUint64, U64: usageCode},
			{Key: "state", Kind: wireUint64, U64: state},
		},
	}
}

func buildDTUHIDKeyboardWire(usageCode, state uint64) dtuhidWireMessage {
	return dtuhidWireMessage{
		MessageType:       dtuhidMsgKeyboard,
		IsBarrier:         false,
		FeatureIdentifier: dtuhidServiceDigitizer,
		Payload: []wireField{
			{Key: "usageCode", Kind: wireUint64, U64: usageCode},
			{Key: "state", Kind: wireUint64, U64: state},
		},
	}
}

func buildDTUHIDConfigureBarrierWire() dtuhidWireMessage {
	return dtuhidWireMessage{
		MessageType:       dtuhidMsgConfigure,
		IsBarrier:         true,
		FeatureIdentifier: dtuhidServiceDigitizer,
	}
}

func buildDTUHIDVendorDefinedWire(usagePage, usage uint16, version uint32, data []byte) dtuhidWireMessage {
	return dtuhidWireMessage{
		MessageType:       dtuhidMsgVendorDefined,
		IsBarrier:         false,
		FeatureIdentifier: dtuhidServiceVendorDefined,
		Payload: []wireField{
			{Key: "usagePage", Kind: wireUint64, U64: uint64(usagePage)},
			{Key: "usage", Kind: wireUint64, U64: uint64(usage)},
			{Key: "version", Kind: wireUint64, U64: uint64(version)},
			{Key: "data", Kind: wireBytes, Bytes: data},
		},
	}
}
