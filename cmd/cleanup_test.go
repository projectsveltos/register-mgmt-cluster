package main

import (
	"context"
	"testing"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	libsveltosv1beta1 "github.com/projectsveltos/libsveltos/api/v1beta1"
)

const (
	sveltosAgentFinalizer = "sveltos-agent.projectsveltos.io/classifier"
	otherFinalizer        = "example.com/other"
)

func newDefaultClassifier(finalizers ...string) *libsveltosv1beta1.Classifier {
	classifier := &libsveltosv1beta1.Classifier{}
	classifier.Name = defaultClassifierName
	classifier.Finalizers = finalizers
	return classifier
}

func newFakeClient(t *testing.T, funcs *interceptor.Funcs, objects ...client.Object) client.Client {
	t.Helper()
	scheme, err := initScheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(*funcs).Build()
}

func defaultClassifierGone(t *testing.T, c client.Client) bool {
	t.Helper()
	err := c.Get(context.TODO(), client.ObjectKey{Name: defaultClassifierName}, &libsveltosv1beta1.Classifier{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	return apierrors.IsNotFound(err)
}

func shortenPollingInterval(t *testing.T) {
	t.Helper()
	previous := cleanupPollingInterval
	cleanupPollingInterval = 10 * time.Millisecond
	t.Cleanup(func() { cleanupPollingInterval = previous })
}

func TestRemoveDefaultClassifierMissing(t *testing.T) {
	c := newFakeClient(t, &interceptor.Funcs{})
	if err := removeDefaultClassifier(context.TODO(), c, time.Second, logr.Discard()); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestRemoveDefaultClassifierCRDMissing(t *testing.T) {
	c := newFakeClient(t, &interceptor.Funcs{
		Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
			return &meta.NoKindMatchError{GroupKind: schema.GroupKind{
				Group: libsveltosv1beta1.GroupVersion.Group, Kind: libsveltosv1beta1.ClassifierKind,
			}}
		},
	})
	if err := removeDefaultClassifier(context.TODO(), c, time.Second, logr.Discard()); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestRemoveDefaultClassifierWithoutFinalizer(t *testing.T) {
	c := newFakeClient(t, &interceptor.Funcs{}, newDefaultClassifier())
	if err := removeDefaultClassifier(context.TODO(), c, time.Second, logr.Discard()); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if !defaultClassifierGone(t, c) {
		t.Fatal("expected the default Classifier to be deleted")
	}
}

// classifier-manager releases the Classifier: the finalizer is not forcibly removed.
func TestRemoveDefaultClassifierReleasedByController(t *testing.T) {
	shortenPollingInterval(t)

	forced := false
	c := newFakeClient(t, &interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			forced = true
			return c.Patch(ctx, obj, patch, opts...)
		},
	}, newDefaultClassifier(libsveltosv1beta1.ClassifierFinalizer))

	done := make(chan error)
	go func() { done <- removeDefaultClassifier(context.TODO(), c, time.Minute, logr.Discard()) }()

	// Act as classifier-manager once the Classifier is being deleted.
	for {
		classifier := &libsveltosv1beta1.Classifier{}
		if err := c.Get(context.TODO(), client.ObjectKey{Name: defaultClassifierName}, classifier); err != nil {
			t.Fatal(err)
		}
		if !classifier.DeletionTimestamp.IsZero() {
			controllerutil.RemoveFinalizer(classifier, libsveltosv1beta1.ClassifierFinalizer)
			if err := c.Update(context.TODO(), classifier); err != nil {
				t.Fatal(err)
			}
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := <-done; err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if forced {
		t.Fatal("expected the finalizer to be left to classifier-manager")
	}
	if !defaultClassifierGone(t, c) {
		t.Fatal("expected the default Classifier to be deleted")
	}
}

// classifier-manager does not release the Classifier in time: the Sveltos finalizers are removed, others are kept.
func TestRemoveDefaultClassifierTimeout(t *testing.T) {
	shortenPollingInterval(t)

	c := newFakeClient(t, &interceptor.Funcs{},
		newDefaultClassifier(libsveltosv1beta1.ClassifierFinalizer, sveltosAgentFinalizer, otherFinalizer))

	if err := removeDefaultClassifier(context.TODO(), c, 50*time.Millisecond, logr.Discard()); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	classifier := &libsveltosv1beta1.Classifier{}
	if err := c.Get(context.TODO(), client.ObjectKey{Name: defaultClassifierName}, classifier); err != nil {
		t.Fatal(err)
	}
	if len(classifier.Finalizers) != 1 || classifier.Finalizers[0] != otherFinalizer {
		t.Fatalf("expected only %q to be left, got %v", otherFinalizer, classifier.Finalizers)
	}
}

func TestRemoveDefaultClassifierTimeoutReleases(t *testing.T) {
	shortenPollingInterval(t)

	c := newFakeClient(t, &interceptor.Funcs{}, newDefaultClassifier(libsveltosv1beta1.ClassifierFinalizer))

	if err := removeDefaultClassifier(context.TODO(), c, 50*time.Millisecond, logr.Discard()); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if !defaultClassifierGone(t, c) {
		t.Fatal("expected the default Classifier to be deleted")
	}
}

func TestRemoveDefaultClassifierCanceled(t *testing.T) {
	shortenPollingInterval(t)

	c := newFakeClient(t, &interceptor.Funcs{}, newDefaultClassifier(libsveltosv1beta1.ClassifierFinalizer))

	ctx, cancel := context.WithTimeout(context.TODO(), 30*time.Millisecond)
	defer cancel()
	if err := removeDefaultClassifier(ctx, c, time.Minute, logr.Discard()); err == nil {
		t.Fatal("expected an error when the context is canceled")
	}
	if defaultClassifierGone(t, c) {
		t.Fatal("expected the finalizer to be kept when the context is canceled")
	}
}

func TestIsSveltosFinalizer(t *testing.T) {
	for finalizer, expected := range map[string]bool{
		libsveltosv1beta1.ClassifierFinalizer: true,
		sveltosAgentFinalizer:                 true,
		"projectsveltos.io/owner":             true,
		otherFinalizer:                        false,
		"notprojectsveltos.io":                false,
		"projectsveltos.io.example.com/x":     false,
		"":                                    false,
	} {
		if got := isSveltosFinalizer(finalizer); got != expected {
			t.Errorf("isSveltosFinalizer(%q) = %v, expected %v", finalizer, got, expected)
		}
	}
}
