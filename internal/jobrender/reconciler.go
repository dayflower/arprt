package jobrender

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	api "github.com/dayflower/arprt/api/v1alpha1"
	"github.com/dayflower/arprt/internal/artifact"
	"github.com/dayflower/arprt/internal/assignment"
	"github.com/dayflower/arprt/internal/devicestate"
	"github.com/dayflower/arprt/internal/imageprocessing"
	"github.com/dayflower/arprt/internal/maintenance"
	"github.com/dayflower/arprt/internal/observe"
	"github.com/dayflower/arprt/internal/screen"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

type Reconciler struct {
	Client          client.Client
	Reader          client.Reader
	Repository      artifact.Repository
	Store           *Store
	Config          Config
	Recorder        events.EventRecorder
	Now             func() time.Time
	DeviceTelemetry *observe.DeviceTelemetry
	// TriggerFor overrides the public execution policy in lifecycle tests.
	TriggerFor func(*api.ArprtScreen) Trigger
	// mu covers complete reconciliation and maintenance operations so cleanup
	// cannot remove runs or artifacts between preparation, publication and
	// durable bookkeeping.
	mu        operationMutex
	flights   map[string]*execution
	lifecycle context.Context
	workers   sync.WaitGroup
	stopping  bool
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

func (r *Reconciler) desired(ctx context.Context, key client.ObjectKey, screenName ...string) (*api.ArprtDevice, *api.ArprtScreen, *state, error) {
	var d api.ArprtDevice
	if err := r.Reader.Get(ctx, key, &d); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil, nil, nil
		}
		return nil, nil, nil, err
	}
	if !d.DeletionTimestamp.IsZero() {
		return &d, nil, nil, nil
	}
	eligible, err := (assignment.Explicit{Reader: r.Reader}).Eligible(ctx, &d)
	if apierrors.IsNotFound(err) || errors.Is(err, assignment.ErrEmpty) {
		return &d, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	s := eligible.Entries[0].Screen
	if len(screenName) > 0 {
		s = nil
		for _, entry := range eligible.Entries {
			candidate := entry.Screen
			if candidate.Name == screenName[0] {
				s = candidate
				break
			}
		}
		if s == nil {
			return &d, nil, nil, nil
		}
	}
	if s.Spec.Source.Job == nil || !s.DeletionTimestamp.IsZero() {
		return &d, s, nil, nil
	}
	resolved := devicestate.Resolved(&d)
	if resolved.Validate() != nil {
		return &d, s, nil, nil
	}
	revision, err := screen.InputRevision(s.Spec)
	if err != nil {
		return nil, nil, nil, err
	}
	trigger := Scheduled
	if screen.IsOnDemand(s.Spec) {
		trigger = OnDemand
	}
	if r.TriggerFor != nil {
		trigger = r.TriggerFor(s)
	}
	if !trigger.valid() {
		return nil, nil, nil, errors.New("invalid Job execution trigger")
	}
	wanted := &state{Trigger: trigger, Namespace: d.Namespace, DeviceName: d.Name, DeviceUID: string(d.UID), ScreenName: s.Name, ScreenGeneration: s.Generation, Unit: artifact.Unit{Namespace: d.Namespace, ScreenUID: string(s.UID), DeviceUID: string(d.UID), Target: resolved.Target, Output: resolved.Output}, Revision: revision}
	if trigger == OnDemand {
		wanted.DeviceGeneration = d.Generation
		wanted.Assignment = eligible.Fingerprint
	}
	return &d, s, wanted, nil
}

func same(a, b *state) bool {
	return a != nil && b != nil && a.Trigger == b.Trigger && a.DeviceUID == b.DeviceUID && a.Unit == b.Unit && a.ScreenGeneration == b.ScreenGeneration && a.Revision == b.Revision && a.DeviceGeneration == b.DeviceGeneration && a.Assignment == b.Assignment
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if err := r.mu.LockContext(ctx); err != nil {
		return ctrl.Result{}, err
	}
	defer r.mu.Unlock()
	// Process each Screen/Device pair once, regardless of repeated playlist
	// positions. A pair remains desired until its last eligible entry is removed.
	names := map[string]bool{}
	var d api.ArprtDevice
	if err := r.Reader.Get(ctx, req.NamespacedName, &d); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	} else if err == nil {
		set, err := (assignment.Explicit{Reader: r.Reader}).Eligible(ctx, &d)
		if err != nil && !apierrors.IsNotFound(err) && !errors.Is(err, assignment.ErrEmpty) {
			return ctrl.Result{}, err
		}
		for _, entry := range set.Entries {
			s := entry.Screen
			if s.Spec.Source.Job != nil {
				names[s.Name] = true
			}
		}
	}
	records, err := r.Store.records()
	if err != nil {
		return ctrl.Result{}, err
	}
	for _, st := range records {
		if st.Namespace == req.Namespace && st.DeviceName == req.Name {
			names[st.ScreenName] = true
		}
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	recordsByName := map[string]state{}
	for _, st := range records {
		if st.Namespace == req.Namespace && st.DeviceName == req.Name {
			recordsByName[st.ScreenName] = st
		}
	}
	// Recover/collect active attempts first, then prefer the oldest due work.
	sort.Slice(ordered, func(i, j int) bool {
		a, b := recordsByName[ordered[i]], recordsByName[ordered[j]]
		if (a.Active != nil) != (b.Active != nil) {
			return a.Active != nil
		}
		if !a.Due.Equal(b.Due) {
			return a.Due.Before(b.Due)
		}
		return ordered[i] < ordered[j]
	})
	result := ctrl.Result{}
	for _, name := range ordered {
		next, err := r.reconcilePair(ctx, req, name)
		if err != nil {
			return ctrl.Result{}, err
		}
		if next.RequeueAfter > 0 && (result.RequeueAfter == 0 || next.RequeueAfter < result.RequeueAfter) {
			result.RequeueAfter = next.RequeueAfter
		}
	}
	return result, nil
}

func (r *Reconciler) reconcilePair(ctx context.Context, req ctrl.Request, screenName string) (result ctrl.Result, err error) {
	d, s, wanted, err := r.desired(ctx, req.NamespacedName, screenName)
	if err != nil {
		return ctrl.Result{}, err
	}
	st, err := r.Store.load(req.Namespace, req.Name, screenName)
	if err != nil {
		return ctrl.Result{}, err
	}
	defer func() {
		// A watch or cleanup reconciliation may outlive the HTTP execution it
		// observes. Its cancellation belongs to that execution, while the worker
		// still receives the error through its own cancelled request context.
		if err == nil || ctx.Err() != nil || st == nil || st.Trigger != OnDemand {
			return
		}
		if f := r.flight(st); f != nil && f.ctx.Err() != nil && errors.Is(err, f.ctx.Err()) {
			result, err = ctrl.Result{}, nil
		}
	}()
	if err := r.syncRendererPair(ctx, st, wanted, d, s); err != nil {
		return ctrl.Result{}, err
	}
	if !same(st, wanted) {
		if st != nil && st.Active != nil {
			// A compatibility or definition change is terminal even if cancellation
			// is interrupted and the desired definition later changes back.
			if st.Active.TerminalReason == "" {
				st.Active.TerminalReason = "ObsoleteAttempt"
				if err := r.Store.save(st); err != nil {
					return ctrl.Result{}, err
				}
			}
			done, err := r.cancel(ctx, st)
			if err != nil {
				return ctrl.Result{}, err
			}
			if !done {
				return ctrl.Result{RequeueAfter: time.Second}, nil
			}
		}
		if wanted == nil {
			if st != nil {
				if err := os.Remove(r.Store.path(req.Namespace, req.Name, screenName)); err != nil && !errors.Is(err, os.ErrNotExist) {
					return ctrl.Result{}, err
				}
			}
			return ctrl.Result{}, nil
		}
		if st == nil {
			if repository, ok := r.Repository.(*artifact.PVC); ok {
				if err := repository.CheckCapacity(ctx, 4096); err != nil {
					if !errors.Is(err, artifact.ErrCapacity) {
						return ctrl.Result{}, err
					}
					if err := r.report(ctx, d, s, false, "StorageCapacityExceeded"); err != nil {
						return ctrl.Result{}, err
					}
					if wanted.Trigger == OnDemand {
						return ctrl.Result{}, artifact.ErrCapacity
					}
					return ctrl.Result{RequeueAfter: time.Minute}, nil
				}
			}
		}
		wanted.Due = r.now()
		if wanted.Trigger == OnDemand {
			wanted.Due = time.Time{}
		}
		if st != nil && st.DeviceUID == wanted.DeviceUID {
			wanted.Sequence = st.Sequence
		}
		var old artifact.Metadata
		err := imageprocessing.RuntimeAdmission.Do(ctx, func(ctx context.Context) error {
			var err error
			old, err = r.Repository.Latest(ctx, wanted.Unit)
			return err
		})
		if err != nil && !errors.Is(err, artifact.ErrNotFound) {
			return ctrl.Result{}, err
		}
		if old.Sequence > wanted.Sequence {
			wanted.Sequence = old.Sequence
		}
		if repository, ok := r.Repository.(*artifact.PVC); ok && !wanted.Unit.Output.IsZero() {
			sequence, err := repository.Sequence(ctx, wanted.Unit)
			if err != nil {
				return ctrl.Result{}, err
			}
			wanted.Sequence = max(wanted.Sequence, sequence)
		}
		if wanted.Trigger == Scheduled && old.Fresh(wanted.Unit, wanted.Revision) {
			interval, _ := screen.EffectiveInterval(s.Spec)
			wanted.Due = old.RenderedAt.Add(interval)
		}
		if s.Spec.Source.Job.State != nil {
			record, err := r.rendererRecord(ctx, wanted, false)
			if err != nil {
				return ctrl.Result{}, err
			}
			wanted.Sequence = max(wanted.Sequence, record.Pairs[artifact.PairKey(wanted.Namespace, wanted.Unit.ScreenUID)].LastSequence)
		}
		st = wanted
		if err := r.Store.save(st); err != nil {
			return ctrl.Result{}, err
		}
	}
	if st.Active != nil {
		return r.advance(ctx, d, s, st)
	}
	if s.Spec.Source.Job.State != nil {
		m, err := r.rendererCandidate(ctx, st)
		if err != nil {
			return ctrl.Result{}, err
		}
		if m.AttemptID != "" {
			if st.Trigger == OnDemand {
				if f := r.flight(st); f != nil {
					f.metadata = m
				}
				return ctrl.Result{}, nil
			}
			return ctrl.Result{RequeueAfter: candidatePollInterval}, nil
		}
	}
	if st.Trigger == OnDemand {
		if f := r.flight(st); f == nil || f.attempted || f.waiters.Load() == 0 || f.ctx.Err() != nil {
			return ctrl.Result{}, nil
		}
	}
	if remaining := st.Due.Sub(r.now()); st.Trigger == Scheduled && remaining > 0 {
		return ctrl.Result{RequeueAfter: remaining}, nil
	}
	// Do not allocate durable attempts/run directories while the global queue is full.
	active, err := r.activeSlots(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	observe.Jobs.Set(float64(active))
	if active >= r.Config.MaxActive {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	result, err = r.prepareAttempt(ctx, d, s, st)
	if err != nil || st.Active == nil {
		return result, err
	}
	return r.advance(ctx, d, s, st)
}

func terminal(job *batchv1.Job) (complete, failed bool) {
	for _, c := range job.Status.Conditions {
		if c.Status == corev1.ConditionTrue {
			if c.Type == batchv1.JobComplete {
				complete = true
			}
			if c.Type == batchv1.JobFailed {
				failed = true
			}
		}
	}
	return
}

func (r *Reconciler) pods(ctx context.Context, st *state) ([]corev1.Pod, error) {
	var pods corev1.PodList
	err := r.Reader.List(ctx, &pods, client.InNamespace(st.Namespace), client.MatchingLabels{"batch.kubernetes.io/job-name": "arprt-render-" + st.Active.ID})
	return pods.Items, err
}

func (r *Reconciler) cancel(ctx context.Context, st *state) (bool, error) {
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: st.Namespace, Name: "arprt-render-" + st.Active.ID}}
	err := r.Reader.Get(ctx, client.ObjectKeyFromObject(job), job)
	if err == nil {
		if err := validateJobOwner(st, job); err != nil {
			return false, err
		}
		options := []client.DeleteOption{client.PropagationPolicy(metav1.DeletePropagationForeground)}
		if job.UID != "" {
			options = append(options, client.Preconditions{UID: &job.UID})
		}
		err = r.Client.Delete(ctx, job, options...)
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return false, err
	}
	pods, err := r.pods(ctx, st)
	if err != nil {
		return false, err
	}
	if len(pods) > 0 {
		return false, nil
	}
	var current batchv1.Job
	err = r.Reader.Get(ctx, client.ObjectKeyFromObject(job), &current)
	if err == nil {
		return false, nil
	}
	if !apierrors.IsNotFound(err) {
		return false, err
	}
	return true, nil
}

func (r *Reconciler) advance(ctx context.Context, d *api.ArprtDevice, s *api.ArprtScreen, st *state) (ctrl.Result, error) {
	a := st.Active
	if a.RendererPair != nil && a.TerminalReason == "" {
		m, err := r.rendererPublished(ctx, st)
		if err != nil {
			return ctrl.Result{}, err
		}
		if m.AttemptID != "" {
			return r.complete(ctx, d, s, st, m)
		}
		record, err := r.rendererRecord(ctx, st, false)
		if err != nil {
			return ctrl.Result{}, err
		}
		pair := record.Pairs[artifact.PairKey(st.Namespace, st.Unit.ScreenUID)]
		if pair.Epoch != a.RendererPair.Epoch || pair.Generation != a.RendererPair.Generation || pair.Definition != a.RendererPair.Definition || pair.DetachedAt != nil {
			return r.failed(ctx, d, s, st, "ObsoleteAttempt")
		}
	}
	if a.Trigger == OnDemand {
		// A durable publication wins a crash between Publish and clearing Active.
		f := r.flight(st)
		if a.TerminalReason == "" && (f == nil || f.id != a.ID) {
			m, err := r.published(ctx, st)
			if err != nil {
				return ctrl.Result{}, err
			}
			if m.AttemptID == a.ID {
				return r.complete(ctx, d, s, st, m)
			}
		}
		if a.TerminalReason == "" {
			switch {
			case f == nil || f.id != a.ID:
				a.TerminalReason = "RequestLost"
			case !r.now().Before(a.Deadline):
				a.TerminalReason = "JobTimedOut"
			case f.ctx.Err() != nil:
				a.TerminalReason = "RequestCancelled"
			}
		}
		if a.TerminalReason == "" {
			ctx = f.ctx
		}
	}
	if a.TerminalReason != "" {
		return r.failed(ctx, d, s, st, a.TerminalReason)
	}
	var job batchv1.Job
	err := r.Reader.Get(ctx, client.ObjectKey{Namespace: st.Namespace, Name: "arprt-render-" + a.ID}, &job)
	if apierrors.IsNotFound(err) {
		return r.submitPrepared(ctx, d, s, st)
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.recoverSubmission(st, &job); err != nil {
		return ctrl.Result{}, err
	}
	return r.observeJob(ctx, d, s, st, &job)
}

func (r *Reconciler) failed(ctx context.Context, d *api.ArprtDevice, s *api.ArprtScreen, st *state, reason string) (ctrl.Result, error) {
	finished := st.Active
	if st.Active != nil {
		st.Active.TerminalReason = reason
		if err := r.Store.save(st); err != nil {
			return ctrl.Result{}, err
		}
		var job batchv1.Job
		err := r.Reader.Get(ctx, client.ObjectKey{Namespace: st.Namespace, Name: "arprt-render-" + st.Active.ID}, &job)
		if err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		complete, failed := terminal(&job)
		if err == nil {
			if err := validateJobOwner(st, &job); err != nil {
				return ctrl.Result{}, err
			}
		}
		if err != nil || (!complete && !failed) {
			done, err := r.cancel(ctx, st)
			if err != nil {
				return ctrl.Result{}, err
			}
			if !done {
				return ctrl.Result{RequeueAfter: time.Second}, nil
			}
		}
	}
	if st.Active != nil {
		observe.Render("Job", st.Active.StartedAt, errors.New("failed"))
	}
	if reason == "CollectionFailed" {
		observe.CollectionFailures.Inc()
	}
	st.Active = nil
	if st.Trigger == OnDemand {
		st.Reason = reason
		st.Due = time.Time{}
		if err := r.Store.save(st); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.finishJobTTL(ctx, st, finished); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.report(ctx, d, s, false, reason); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}
	st.Failures = min(st.Failures+1, 7)
	st.Reason = reason
	delay := min(5*time.Second*time.Duration(1<<uint(st.Failures-1)), 5*time.Minute)
	if st.Failures >= 7 {
		interval, _ := screen.EffectiveInterval(s.Spec)
		delay = max(delay, interval)
	}
	st.Due = r.now().Add(delay)
	if err := r.Store.save(st); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.finishJobTTL(ctx, st, finished); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.report(ctx, d, s, false, reason); err != nil {
		return ctrl.Result{}, err
	}
	if r.Recorder != nil {
		r.Recorder.Eventf(d, nil, corev1.EventTypeWarning, reason, "Render", "Job rendering failed; compatible prior output is retained")
	}
	return ctrl.Result{RequeueAfter: delay}, nil
}

func (r *Reconciler) report(ctx context.Context, d *api.ArprtDevice, s *api.ArprtScreen, ready bool, reason string) error {
	ctrl.LoggerFrom(ctx).Info("Job render state", "namespace", d.Namespace, "device", d.Name, "screen", s.Name, "reason", reason)
	status := metav1.ConditionFalse
	if ready {
		status = metav1.ConditionTrue
	}
	message := "Job output is pending or failed; check Job status, paths and PNG contract"
	if ready {
		message = "Validated Job image available"
	}
	objects := []client.Object{s}
	if d.Spec.ScreenRef != nil {
		objects = append(objects, d)
	}
	for _, obj := range objects {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			current := obj.DeepCopyObject().(client.Object)
			if err := r.Reader.Get(ctx, client.ObjectKeyFromObject(obj), current); err != nil {
				return client.IgnoreNotFound(err)
			}
			if current.GetUID() != obj.GetUID() || current.GetGeneration() != obj.GetGeneration() {
				return nil
			}
			before := current.DeepCopyObject().(client.Object)
			condition := metav1.Condition{Type: "RenderReady", Status: status, Reason: reason, Message: message, ObservedGeneration: current.GetGeneration()}
			switch v := current.(type) {
			case *api.ArprtDevice:
				meta.SetStatusCondition(&v.Status.Conditions, condition)
			case *api.ArprtScreen:
				condition.Type = "Ready"
				meta.SetStatusCondition(&v.Status.Conditions, condition)
				v.Status.ObservedGeneration = v.Generation
			}
			if reflect.DeepEqual(current, before) {
				return nil
			}
			return r.Client.Status().Patch(ctx, current, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	enqueue := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		var devices api.ArprtDeviceList
		if err := r.Client.List(ctx, &devices, client.InNamespace(obj.GetNamespace())); err != nil {
			return nil
		}
		var requests []reconcile.Request
		for _, d := range devices.Items {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&d)})
		}
		return requests
	})
	return ctrl.NewControllerManagedBy(mgr).Named("job-renderer").For(&api.ArprtDevice{}).Owns(&batchv1.Job{}).Watches(&api.ArprtScreen{}, enqueue, builder.WithPredicates(predicate.GenerationChangedPredicate{})).Watches(&api.ArprtPlaylist{}, enqueue, builder.WithPredicates(predicate.GenerationChangedPredicate{})).Complete(r)
}

func (r *Reconciler) NeedLeaderElection() bool { return false }
func (r *Reconciler) Start(ctx context.Context) error {
	defer r.stopExecutions()
	r.mu.Lock()
	r.lifecycle = ctx
	for _, f := range r.flights {
		if f.stop == nil {
			f.stop = context.AfterFunc(ctx, f.cancel)
		}
	}
	r.mu.Unlock()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		r.runMaintenance(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// runMaintenance observes the full Job cleanup and storage collection pass.
func (r *Reconciler) runMaintenance(ctx context.Context) {
	err := r.maintenance(ctx)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		maintenance.LogFailure(ctx, "Job storage maintenance failed; retained data is protected", err)
		return
	}
	observe.MaintenanceSucceeded(r.now())
}

func (r *Reconciler) maintenance(ctx context.Context) (err error) {
	stage := "lock-job-maintenance"
	defer func() { err = observe.AtMaintenanceStage(stage, err) }()
	if err := r.mu.LockContext(ctx); err != nil {
		return err
	}
	defer r.mu.Unlock()
	active := map[string]bool{}
	queued := 0
	stage = "maintain-job-records"
	err = r.Store.walkRecords(currentPairRecords, func(entry os.DirEntry, st *state) error {
		if st == nil { // Pending-file policy remains under the maintenance lock.
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Mode().IsRegular() && r.now().Sub(info.ModTime()) >= time.Hour {
				if err := os.Remove(filepath.Join(r.Store.Root, "jobs", entry.Name())); err != nil {
					return err
				}
			}
			return nil
		}
		if st.Trigger == Scheduled && st.Active == nil && !st.Due.After(r.now()) {
			queued++
		}
		d, s, desired, err := r.desired(ctx, client.ObjectKey{Namespace: st.Namespace, Name: st.DeviceName}, st.ScreenName)
		if err != nil {
			return err
		}
		if err := r.syncRendererPair(ctx, st, desired, d, s); err != nil {
			return err
		}
		if !same(st, desired) {
			if st.Active != nil {
				if st.Active.TerminalReason == "" {
					st.Active.TerminalReason = "ObsoleteAttempt"
					if err := r.Store.save(st); err != nil {
						return err
					}
				}
				done, err := r.cancel(ctx, st)
				if err != nil {
					return err
				}
				if !done {
					active[st.Active.ID] = true
					return nil
				}
			}
			if err = os.Remove(filepath.Join(r.Store.Root, "jobs", entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else if s.Spec.Source.Job.State != nil && st.Trigger == Scheduled {
			if _, err := r.reconcilePair(ctx, clientRequest(st), st.ScreenName); err != nil {
				return err
			}
			current, err := r.Store.load(st.Namespace, st.DeviceName, st.ScreenName)
			if err != nil {
				return err
			}
			if current != nil && current.Active != nil {
				active[current.Active.ID] = true
			}
		} else if st.Active != nil {
			if st.Trigger == OnDemand && r.flight(st) == nil {
				if _, err := r.advance(ctx, d, s, st); err != nil {
					return err
				}
			}
			if st.Active != nil {
				active[st.Active.ID] = true
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	observe.Queue.Set(float64(queued))
	attempts := make(map[string]bool, len(active))
	for id := range active {
		attempts[id] = true
	}
	// Jobs can disappear before their Pods. Keep every remaining run mounted by
	// a managed Pod visible to GC, even without a scheduler or Job record.
	var pods corev1.PodList
	stage = "list-job-pods"
	if err := r.Reader.List(ctx, &pods, client.InNamespace(r.Config.Namespace), client.MatchingLabels{managedLabel: "true"}); err != nil {
		return err
	}
	for _, pod := range pods.Items {
		id := strings.TrimPrefix(pod.Labels["batch.kubernetes.io/job-name"], "arprt-render-")
		if validID(id) {
			active[id] = true
		}
	}
	var jobs batchv1.JobList
	stage = "list-jobs"
	if err = r.Reader.List(ctx, &jobs, client.InNamespace(r.Config.Namespace), client.MatchingLabels{managedLabel: "true"}); err != nil {
		return err
	}
	stage = "count-active-jobs"
	running, err := r.activeSlots(ctx)
	if err != nil {
		return err
	}
	observe.Jobs.Set(float64(running))
	stage = "clean-up-jobs"
	for i := range jobs.Items {
		job := &jobs.Items[i]
		id := strings.TrimPrefix(job.Name, "arprt-render-")
		if !validID(id) {
			continue
		}
		// Every existing Job protects its run until both Job and Pods disappear.
		active[id] = true
		if attempts[id] {
			continue
		}
		complete, failed := terminal(job)
		if complete || failed {
			if err := r.applyJobTTL(ctx, job); err != nil {
				return err
			}
			continue
		}
		// Untracked nonterminal work still needs explicit cancellation.
		if err := validateManagedJob(job); err != nil {
			return err
		}
		options := []client.DeleteOption{client.PropagationPolicy(metav1.DeletePropagationForeground)}
		if job.UID != "" {
			options = append(options, client.Preconditions{UID: &job.UID})
		}
		if err := r.Client.Delete(ctx, job, options...); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	stage = "collect-job-runs"
	runs, err := os.ReadDir(filepath.Join(r.Store.Root, "runs"))
	if err != nil {
		return err
	}
	for _, entry := range runs {
		if !validID(entry.Name()) || active[entry.Name()] {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if r.now().Sub(info.ModTime()) >= time.Hour {
			if err = os.RemoveAll(r.Store.run(entry.Name())); err != nil {
				return err
			}
		}
	}
	if repository, ok := r.Repository.(*artifact.PVC); ok {
		stage = "collect-storage"
		return (&maintenance.StorageMaintenance{Reader: r.Reader, Repository: repository, Namespace: r.Config.Namespace, Refresh: r.Config.Refresh, DeviceTelemetry: r.DeviceTelemetry}).Collect(ctx, r.now())
	}
	return nil
}
