package main

import (
	"context"
	"time"

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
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

var _ = Describe("removeDefaultClassifier", func() {
	var (
		ctx    context.Context
		logger logr.Logger
	)

	newDefaultClassifier := func(finalizers ...string) *libsveltosv1beta1.Classifier {
		classifier := &libsveltosv1beta1.Classifier{}
		classifier.Name = defaultClassifierName
		classifier.Finalizers = finalizers
		return classifier
	}

	newFakeClient := func(funcs *interceptor.Funcs, objects ...client.Object) client.Client {
		scheme, err := initScheme()
		Expect(err).ToNot(HaveOccurred())
		return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(*funcs).Build()
	}

	getDefaultClassifier := func(c client.Client) (*libsveltosv1beta1.Classifier, error) {
		classifier := &libsveltosv1beta1.Classifier{}
		err := c.Get(ctx, client.ObjectKey{Name: defaultClassifierName}, classifier)
		return classifier, err
	}

	expectDefaultClassifierGone := func(c client.Client) {
		_, err := getDefaultClassifier(c)
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "expected the default Classifier to be deleted, got %v", err)
	}

	BeforeEach(func() {
		ctx = context.TODO()
		logger = logr.Discard()

		previous := cleanupPollingInterval
		cleanupPollingInterval = 10 * time.Millisecond
		DeferCleanup(func() { cleanupPollingInterval = previous })
	})

	It("succeeds when the default Classifier does not exist", func() {
		c := newFakeClient(&interceptor.Funcs{})
		Expect(removeDefaultClassifier(ctx, c, time.Second, logger)).To(Succeed())
	})

	It("succeeds when the Classifier CRD does not exist", func() {
		c := newFakeClient(&interceptor.Funcs{
			Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
				return &meta.NoKindMatchError{GroupKind: schema.GroupKind{
					Group: libsveltosv1beta1.GroupVersion.Group, Kind: libsveltosv1beta1.ClassifierKind,
				}}
			},
		})
		Expect(removeDefaultClassifier(ctx, c, time.Second, logger)).To(Succeed())
	})

	It("deletes a default Classifier without finalizers", func() {
		c := newFakeClient(&interceptor.Funcs{}, newDefaultClassifier())
		Expect(removeDefaultClassifier(ctx, c, time.Second, logger)).To(Succeed())
		expectDefaultClassifierGone(c)
	})

	It("leaves the finalizer to classifier-manager when it releases the Classifier in time", func() {
		forced := false
		c := newFakeClient(&interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch,
				opts ...client.PatchOption) error {

				forced = true
				return c.Patch(ctx, obj, patch, opts...)
			},
		}, newDefaultClassifier(libsveltosv1beta1.ClassifierFinalizer))

		done := make(chan error)
		go func() {
			defer GinkgoRecover()
			done <- removeDefaultClassifier(ctx, c, time.Minute, logger)
		}()

		By("acting as classifier-manager once the Classifier is being deleted")
		Eventually(func() bool {
			classifier, err := getDefaultClassifier(c)
			return err == nil && !classifier.DeletionTimestamp.IsZero()
		}, time.Second, 5*time.Millisecond).Should(BeTrue())

		classifier, err := getDefaultClassifier(c)
		Expect(err).ToNot(HaveOccurred())
		controllerutil.RemoveFinalizer(classifier, libsveltosv1beta1.ClassifierFinalizer)
		Expect(c.Update(ctx, classifier)).To(Succeed())

		Eventually(done, time.Second).Should(Receive(BeNil()))
		Expect(forced).To(BeFalse(), "expected the finalizer to be left to classifier-manager")
		expectDefaultClassifierGone(c)
	})

	It("removes the Sveltos finalizers and keeps the others when the Classifier is not released in time", func() {
		c := newFakeClient(&interceptor.Funcs{},
			newDefaultClassifier(libsveltosv1beta1.ClassifierFinalizer, sveltosAgentFinalizer, otherFinalizer))

		Expect(removeDefaultClassifier(ctx, c, 50*time.Millisecond, logger)).To(Succeed())

		classifier, err := getDefaultClassifier(c)
		Expect(err).ToNot(HaveOccurred())
		Expect(classifier.Finalizers).To(ConsistOf(otherFinalizer))
	})

	It("lets the Classifier be deleted when only Sveltos finalizers hold it and it is not released in time", func() {
		c := newFakeClient(&interceptor.Funcs{}, newDefaultClassifier(libsveltosv1beta1.ClassifierFinalizer))

		Expect(removeDefaultClassifier(ctx, c, 50*time.Millisecond, logger)).To(Succeed())
		expectDefaultClassifierGone(c)
	})

	It("returns an error and keeps the finalizers when the context is canceled", func() {
		c := newFakeClient(&interceptor.Funcs{}, newDefaultClassifier(libsveltosv1beta1.ClassifierFinalizer))

		canceledCtx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
		defer cancel()
		Expect(removeDefaultClassifier(canceledCtx, c, time.Minute, logger)).ToNot(Succeed())

		classifier, err := getDefaultClassifier(c)
		Expect(err).ToNot(HaveOccurred())
		Expect(classifier.Finalizers).To(ConsistOf(libsveltosv1beta1.ClassifierFinalizer))
	})
})

var _ = DescribeTable("isSveltosFinalizer",
	func(finalizer string, expected bool) {
		Expect(isSveltosFinalizer(finalizer)).To(Equal(expected))
	},
	Entry("classifier-manager finalizer", libsveltosv1beta1.ClassifierFinalizer, true),
	Entry("sveltos-agent finalizer", sveltosAgentFinalizer, true),
	Entry("bare domain with a path", "projectsveltos.io/owner", true),
	Entry("finalizer of another domain", otherFinalizer, false),
	Entry("domain that only ends with projectsveltos.io", "notprojectsveltos.io", false),
	Entry("domain that only starts with projectsveltos.io", "projectsveltos.io.example.com/x", false),
	Entry("empty finalizer", "", false),
)
