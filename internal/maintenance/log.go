package maintenance

import (
	"context"
	"errors"
	"net/http"
	"os"
	"syscall"

	"github.com/dayflower/arprt/internal/artifact"
	"github.com/dayflower/arprt/internal/observe"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
)

func LogFailure(ctx context.Context, message string, err error) {
	observe.Maintenance.WithLabelValues("failure").Inc()
	observe.StorageErrors.WithLabelValues("maintenance").Inc()
	ctrl.LoggerFrom(ctx).Info(message, "reason", "StorageMaintenanceFailed",
		"stage", observe.MaintenanceStage(err), "error", failureText(err))
}

// Use fixed error descriptions. Filesystem, decoder and API errors can contain
// paths, record contents or API object data in their original messages.
func failureText(err error) string {
	for _, kind := range []error{
		artifact.ErrCorrupt, artifact.ErrPending, artifact.ErrCapacity, artifact.ErrNotFound,
		artifact.ErrObsolete, artifact.ErrIdentityConflict, context.Canceled, context.DeadlineExceeded,
		os.ErrNotExist, os.ErrPermission, os.ErrExist,
	} {
		if errors.Is(err, kind) {
			return kind.Error()
		}
	}
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return errno.Error()
	}
	if _, ok := errors.AsType[*os.PathError](err); ok {
		return "filesystem operation failed"
	}
	if _, ok := errors.AsType[*os.LinkError](err); ok {
		return "filesystem operation failed"
	}
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		if text := http.StatusText(int(status.Status().Code)); text != "" {
			return "Kubernetes API: " + text
		}
		return "Kubernetes API request failed"
	}
	return "unexpected maintenance error"
}
