package tui

type ViewKind int

const (
	ViewOverview ViewKind = iota
	ViewInference
	ViewRequests
	ViewTraffic
	ViewCapture
)

const viewCount = int(ViewCapture) + 1

func (v ViewKind) String() string {
	switch v {
	case ViewOverview:
		return "Overview"
	case ViewInference:
		return "Inference"
	case ViewRequests:
		return "Requests"
	case ViewTraffic:
		return "Traffic"
	case ViewCapture:
		return "Capture"
	default:
		return "Unknown"
	}
}

func nextView(v ViewKind) ViewKind {
	n := int(v)
	if n < 0 || n >= viewCount-1 {
		return ViewOverview
	}
	return ViewKind(n + 1)
}

func prevView(v ViewKind) ViewKind {
	n := int(v)
	if n <= 0 || n >= viewCount {
		return ViewCapture
	}
	return ViewKind(n - 1)
}
