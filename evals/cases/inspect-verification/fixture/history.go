package retention

type History struct{ draft, last string }

func (h *History) Observe(text string, tool bool) {
	if text != "" {
		h.last = text
	}
	if tool {
		h.draft = ""
		return
	}
	h.draft = text
}

func (h History) Result() string {
	if h.draft != "" {
		return h.draft
	}
	return h.last
}
