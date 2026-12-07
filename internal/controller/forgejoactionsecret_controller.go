/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	forgejoschrankedev1alpha1 "github.com/theodor-franke/forgejo-operator/api/v1alpha1"
)

// actionSecretFinalizer is set on every ForgejoActionSecret so the operator
// can delete the corresponding Actions secret in Forgejo before the CR
// itself is removed from the cluster.
const actionSecretFinalizer = "forgejo.schranke.de/actionsecret-finalizer"

// ForgejoActionSecretReconciler reconciles a ForgejoActionSecret object
type ForgejoActionSecretReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=forgejo.schranke.de,resources=forgejoactionsecrets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=forgejo.schranke.de,resources=forgejoactionsecrets/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=forgejo.schranke.de,resources=forgejoactionsecrets/finalizers,verbs=update
// +kubebuilder:rbac:groups=forgejo.schranke.de,resources=forgejoorganizations,verbs=get;list;watch
// +kubebuilder:rbac:groups=forgejo.schranke.de,resources=forgejorepositories,verbs=get;list;watch
// +kubebuilder:rbac:groups=forgejo.schranke.de,resources=forgejoes,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch

// Reconcile creates or updates a Forgejo Actions secret on the organization
// or repository targeted by spec.organizationRef, spec.repositoryRef, or
// spec.repository, using the value of a key in a Kubernetes Secret.
// Forgejo's Actions secrets are write-only (the API never returns a value,
// only its name), so there is no way to detect drift by reading the remote
// value back: every successful reconcile just re-applies it
// unconditionally, which is safe since the upsert is idempotent.
func (r *ForgejoActionSecretReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	actionSecret := &forgejoschrankedev1alpha1.ForgejoActionSecret{}
	if err := r.Get(ctx, req.NamespacedName, actionSecret); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !actionSecret.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, actionSecret)
	}

	if !controllerutil.ContainsFinalizer(actionSecret, actionSecretFinalizer) {
		controllerutil.AddFinalizer(actionSecret, actionSecretFinalizer)
		if err := r.Update(ctx, actionSecret); err != nil {
			return ctrl.Result{}, err
		}
	}

	target, err := r.resolveTarget(ctx, actionSecret)
	if err != nil {
		log.Error(err, "unable to resolve action secret target")
		return r.setStatus(ctx, actionSecret, statusError, err.Error())
	}

	apiClient, err := buildAPIClient(ctx, r.Client, target.instance)
	if err != nil {
		log.Error(err, "unable to build Forgejo API client")
		return r.setStatus(ctx, actionSecret, statusError, err.Error())
	}

	valueFrom := actionSecret.Spec.ValueFrom
	value, err := fetchSecretKey(ctx, r.Client, valueFrom.SecretNamespace, valueFrom.SecretName, valueFrom.Key)
	if err != nil {
		log.Error(err, "unable to read action secret value")
		return r.setStatus(ctx, actionSecret, statusError, err.Error())
	}

	if target.repo == "" {
		err = apiClient.UpsertOrgActionSecret(ctx, target.owner, actionSecret.Spec.Name, value)
	} else {
		err = apiClient.UpsertRepoActionSecret(ctx, target.owner, target.repo, actionSecret.Spec.Name, value)
	}
	if err != nil {
		log.Error(err, "unable to upsert action secret on Forgejo instance", "owner", target.owner, "repository", target.repo)
		return r.setStatus(ctx, actionSecret, statusError, err.Error())
	}

	return r.setStatus(ctx, actionSecret, statusReady, "")
}

// errNoActionSecretTarget is returned by resolveTarget when the spec doesn't
// set exactly one target. There's nothing on Forgejo such an object could
// have created, so deletion treats it like a missing reference.
var errNoActionSecretTarget = errors.New("exactly one of spec.organizationRef, spec.repositoryRef, or spec.repository must be set")

// actionSecretTarget is where on Forgejo an action secret lives: an
// organization (repo empty) or a repository owned by owner.
type actionSecretTarget struct {
	instance *forgejoschrankedev1alpha1.Forgejo
	owner    string
	repo     string
}

// resolveTarget follows whichever of spec.organizationRef,
// spec.repositoryRef, or spec.repository is set down to a Forgejo instance
// and owner/repository pair. Lookup failures are wrapped with %w, so
// callers can still detect a missing referenced object via
// apierrors.IsNotFound. The exactly-one-of rule is enforced at admission
// time by the validating webhook; it's re-checked here only so an object
// that somehow bypassed it gets a clear Error status instead of a panic.
func (r *ForgejoActionSecretReconciler) resolveTarget(ctx context.Context, actionSecret *forgejoschrankedev1alpha1.ForgejoActionSecret) (*actionSecretTarget, error) {
	spec := actionSecret.Spec

	var (
		orgRef   forgejoschrankedev1alpha1.OrganizationRef
		orgRefNS string // namespace orgRef is relative to
		repoName string
	)
	switch {
	case spec.OrganizationRef != nil && spec.RepositoryRef == nil && spec.Repository == nil:
		orgRef, orgRefNS = *spec.OrganizationRef, actionSecret.Namespace

	case spec.RepositoryRef != nil && spec.OrganizationRef == nil && spec.Repository == nil:
		repoNS := spec.RepositoryRef.Namespace
		if repoNS == "" {
			repoNS = actionSecret.Namespace
		}
		repo, err := resolveRepository(ctx, r.Client, repoNS, spec.RepositoryRef.Name)
		if err != nil {
			return nil, fmt.Errorf("resolving ForgejoRepository %s/%s: %w", repoNS, spec.RepositoryRef.Name, err)
		}
		orgRef, orgRefNS, repoName = repo.Spec.OrganizationRef, repo.Namespace, repo.Name

	case spec.Repository != nil && spec.OrganizationRef == nil && spec.RepositoryRef == nil:
		orgRef, orgRefNS, repoName = spec.Repository.OrganizationRef, actionSecret.Namespace, spec.Repository.Name

	default:
		return nil, errNoActionSecretTarget
	}

	orgNS := organizationRefNamespace(orgRef, orgRefNS)
	org, err := resolveOrganization(ctx, r.Client, orgNS, orgRef.Name)
	if err != nil {
		return nil, fmt.Errorf("resolving ForgejoOrganization %s/%s: %w", orgNS, orgRef.Name, err)
	}
	instance, err := resolveInstance(ctx, r.Client, org.Spec.InstanceRef.Name)
	if err != nil {
		return nil, fmt.Errorf("resolving Forgejo instance %q: %w", org.Spec.InstanceRef.Name, err)
	}
	return &actionSecretTarget{instance: instance, owner: org.Name, repo: repoName}, nil
}

// reconcileDelete removes the Actions secret from the Forgejo instance and
// then releases the finalizer so the ForgejoActionSecret object itself can
// be garbage collected. If anything along the reference chain is already
// gone (ForgejoRepository, ForgejoOrganization, or Forgejo instance), there
// is nothing left to clean up through it, so deletion proceeds anyway.
func (r *ForgejoActionSecretReconciler) reconcileDelete(ctx context.Context, actionSecret *forgejoschrankedev1alpha1.ForgejoActionSecret) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	if !controllerutil.ContainsFinalizer(actionSecret, actionSecretFinalizer) {
		return ctrl.Result{}, nil
	}

	target, err := r.resolveTarget(ctx, actionSecret)
	switch {
	case apierrors.IsNotFound(err), errors.Is(err, errNoActionSecretTarget):
		log.Info("referenced object no longer exists, skipping remote action secret cleanup", "reason", err.Error())
	case err != nil:
		return ctrl.Result{}, err
	default:
		apiClient, err := buildAPIClient(ctx, r.Client, target.instance)
		if err != nil {
			return ctrl.Result{}, err
		}
		if target.repo == "" {
			err = apiClient.DeleteOrgActionSecret(ctx, target.owner, actionSecret.Spec.Name)
		} else {
			err = apiClient.DeleteRepoActionSecret(ctx, target.owner, target.repo, actionSecret.Spec.Name)
		}
		if err != nil {
			return ctrl.Result{}, err
		}
	}

	controllerutil.RemoveFinalizer(actionSecret, actionSecretFinalizer)
	if err := r.Update(ctx, actionSecret); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *ForgejoActionSecretReconciler) setStatus(ctx context.Context, actionSecret *forgejoschrankedev1alpha1.ForgejoActionSecret, status, message string) (ctrl.Result, error) {
	actionSecret.Status.Status = status
	actionSecret.Status.Message = message
	if err := r.Status().Update(ctx, actionSecret); err != nil {
		return ctrl.Result{}, err
	}
	if status != statusReady {
		return ctrl.Result{}, fmt.Errorf("%s", message)
	}
	return ctrl.Result{}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *ForgejoActionSecretReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&forgejoschrankedev1alpha1.ForgejoActionSecret{}).
		Named("forgejoactionsecret").
		Complete(r)
}
