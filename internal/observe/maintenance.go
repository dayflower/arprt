package observe

import "errors"

type maintenanceError struct {
	stage string
	err   error
}

func (e *maintenanceError) Error() string { return e.stage + ": " + e.err.Error() }
func (e *maintenanceError) Unwrap() error { return e.err }

// AtMaintenanceStage preserves the most specific stage when passes are nested.
func AtMaintenanceStage(stage string, err error) error {
	var staged *maintenanceError
	if err == nil || errors.As(err, &staged) {
		return err
	}
	return &maintenanceError{stage: stage, err: err}
}

func MaintenanceStage(err error) string {
	var staged *maintenanceError
	if errors.As(err, &staged) {
		return staged.stage
	}
	return "unknown"
}
