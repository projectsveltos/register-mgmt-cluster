package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	libsveltosv1beta1 "github.com/projectsveltos/libsveltos/api/v1beta1"
	logs "github.com/projectsveltos/libsveltos/lib/logsettings"
)

const (
	defaultClassifierName  = "default-classifier"
	sveltosFinalizerDomain = "projectsveltos.io"
)

var (
	// cleanupPollingInterval is how often removeDefaultClassifier checks whether the Classifier is gone.
	cleanupPollingInterval = 2 * time.Second
)

// removeDefaultClassifier deletes the default Classifier created by deployDefaultClassifierInstance
// and waits for classifier-manager to release it.
//
// It must run while classifier-manager is still running, i.e. before an uninstall removes it. Helm
// does not own the default Classifier, so nothing else deletes it. Once classifier-manager is gone,
// nothing removes the Classifier's finalizer, and deleting the Classifier CRD hangs on it forever.
//
// If classifier-manager has not released the Classifier within timeout, for instance because a
// managed cluster is unreachable, its Sveltos finalizers are removed here so that the uninstall can
// complete.
func removeDefaultClassifier(ctx context.Context, c client.Client, timeout time.Duration,
	logger logr.Logger) error {

	classifier := &libsveltosv1beta1.Classifier{}
	classifier.Name = defaultClassifierName

	logger.V(logs.LogInfo).Info(fmt.Sprintf("Deleting Classifier %s", defaultClassifierName))
	if err := c.Delete(ctx, classifier); err != nil {
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return nil
		}
		return fmt.Errorf("failed to delete Classifier %s: %w", defaultClassifierName, err)
	}

	err := wait.PollUntilContextTimeout(ctx, cleanupPollingInterval, timeout, true,
		func(ctx context.Context) (bool, error) {
			err := c.Get(ctx, client.ObjectKeyFromObject(classifier), &libsveltosv1beta1.Classifier{})
			if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
				return true, nil
			}
			if err != nil {
				logger.V(logs.LogInfo).Info(fmt.Sprintf("failed to get Classifier %s: %v", defaultClassifierName, err))
			}
			return false, nil
		})
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	logger.V(logs.LogInfo).Info(fmt.Sprintf(
		"Classifier %s was not released within %s, removing its Sveltos finalizers", defaultClassifierName, timeout))
	return releaseClassifier(ctx, c, client.ObjectKeyFromObject(classifier))
}

// releaseClassifier removes the Sveltos finalizers from the Classifier: the one of classifier-manager,
// and the one sveltos-agent adds when it runs in the management cluster.
func releaseClassifier(ctx context.Context, c client.Client, key client.ObjectKey) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		classifier := &libsveltosv1beta1.Classifier{}
		if err := c.Get(ctx, key, classifier); err != nil {
			if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
				return nil
			}
			return err
		}

		kept := slices.DeleteFunc(slices.Clone(classifier.Finalizers), isSveltosFinalizer)
		if len(kept) == len(classifier.Finalizers) {
			return nil
		}

		patch := client.MergeFromWithOptions(classifier.DeepCopy(), client.MergeFromWithOptimisticLock{})
		classifier.Finalizers = kept
		return client.IgnoreNotFound(c.Patch(ctx, classifier, patch))
	})
}

// isSveltosFinalizer reports whether the finalizer belongs to the projectsveltos.io domain, both in
// the bare form (classifierfinalizer.projectsveltos.io) and the qualified one
// (sveltos-agent.projectsveltos.io/classifier).
func isSveltosFinalizer(finalizer string) bool {
	domain, _, _ := strings.Cut(finalizer, "/")
	return domain == sveltosFinalizerDomain || strings.HasSuffix(domain, "."+sveltosFinalizerDomain)
}
