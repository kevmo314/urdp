package input

func clipboardVersion() string {
	text, _ := readClipboard()
	return text
}
