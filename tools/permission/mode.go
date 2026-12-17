package permission

// Mode selects the approval policy. Its zero value requires manual approval.
type Mode int32

const (
	ModeManual Mode = iota
	ModeAuto
	ModeFull
)

// Name is the stable approval mode used in saved access observations.
func (current Mode) Name() string {
	switch current {
	case ModeManual:
		return "manual"
	case ModeAuto:
		return "auto"
	case ModeFull:
		return "full"
	}
	return "unknown"
}
