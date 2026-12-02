package lifecycle

import "fmt"

type State int

const (
	StateHibernated State = iota
	StateStarting
	StateRunning
	StateStopping
	StateInstalling
	StateInstallFailed
	StateStartFailed // boot failed repeatedly; auto-wake latched off until a manual retry
)

func (s State) String() string {
	switch s {
	case StateHibernated:
		return "HIBERNATED"
	case StateStarting:
		return "STARTING"
	case StateRunning:
		return "RUNNING"
	case StateStopping:
		return "STOPPING"
	case StateInstalling:
		return "INSTALLING"
	case StateInstallFailed:
		return "INSTALL_FAILED"
	case StateStartFailed:
		return "START_FAILED"
	default:
		return "UNKNOWN"
	}
}

// DBString is the lowercase canonical name used for persistence.
func (s State) DBString() string {
	switch s {
	case StateHibernated:
		return "hibernated"
	case StateStarting:
		return "starting"
	case StateRunning:
		return "running"
	case StateStopping:
		return "stopping"
	case StateInstalling:
		return "installing"
	case StateInstallFailed:
		return "install_failed"
	case StateStartFailed:
		return "start_failed"
	default:
		return "unknown"
	}
}

// ParseState converts a DB/wire string back to a State value.
func ParseState(s string) (State, error) {
	switch s {
	case "hibernated":
		return StateHibernated, nil
	case "starting":
		return StateStarting, nil
	case "running":
		return StateRunning, nil
	case "stopping":
		return StateStopping, nil
	case "installing":
		return StateInstalling, nil
	case "install_failed":
		return StateInstallFailed, nil
	case "start_failed":
		return StateStartFailed, nil
	default:
		return 0, fmt.Errorf("unknown state %q", s)
	}
}

var allowed = map[State]map[State]bool{
	StateHibernated:    {StateStarting: true, StateInstalling: true},
	StateStarting:      {StateRunning: true, StateHibernated: true, StateStartFailed: true},
	StateRunning:       {StateStopping: true},
	StateStopping:      {StateHibernated: true},
	StateInstalling:    {StateHibernated: true, StateInstallFailed: true},
	StateInstallFailed: {StateInstalling: true},
	StateStartFailed:   {StateStarting: true, StateHibernated: true},
}

func CanTransition(from, to State) bool {
	return allowed[from][to]
}
