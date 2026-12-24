package jscompat

func ToString(v any) string {
	if _, undefined := v.(Undefined); undefined {
		return "undefined"
	}
	return stringify(v)
}

func JSONStringify(v any) string {
	if _, undefined := v.(Undefined); undefined {
		return "undefined"
	}
	text, err := Marshal(v)
	if err != nil {
		return "undefined"
	}
	return text
}
