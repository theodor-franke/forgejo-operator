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

package v1alpha1

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	forgejoschrankedev1alpha1 "github.com/theodor-franke/forgejo-operator/api/v1alpha1"
)

// log is for logging in this package.
var forgejoactionsecretlog = logf.Log.WithName("forgejoactionsecret-resource")

// SetupForgejoActionSecretWebhookWithManager registers the webhook for ForgejoActionSecret in the manager.
func SetupForgejoActionSecretWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr).For(&forgejoschrankedev1alpha1.ForgejoActionSecret{}).
		WithValidator(&ForgejoActionSecretCustomValidator{}).
		Complete()
}

// NOTE: The 'path' attribute must follow a specific pattern and should not be modified directly here.
// Modifying the path for an invalid path can cause API server errors; failing to locate the webhook.
// +kubebuilder:webhook:path=/validate-forgejo-schranke-de-v1alpha1-forgejoactionsecret,mutating=false,failurePolicy=fail,sideEffects=None,groups=forgejo.schranke.de,resources=forgejoactionsecrets,verbs=create;update,versions=v1alpha1,name=vforgejoactionsecret-v1alpha1.kb.io,admissionReviewVersions=v1

// ForgejoActionSecretCustomValidator validates that a ForgejoActionSecret
// targets exactly one of an organization (spec.organizationRef), a managed
// repository (spec.repositoryRef), or a repository by name
// (spec.repository), and that this target never changes after creation:
// retargeting would leave the already-created secret behind on the old
// organization/repository, since the finalizer only ever cleans up the
// current target.
type ForgejoActionSecretCustomValidator struct{}

var _ webhook.CustomValidator = &ForgejoActionSecretCustomValidator{}

// ValidateCreate implements webhook.CustomValidator so a webhook will be registered for the type ForgejoActionSecret.
func (v *ForgejoActionSecretCustomValidator) ValidateCreate(_ context.Context, obj runtime.Object) (admission.Warnings, error) {
	actionSecret, ok := obj.(*forgejoschrankedev1alpha1.ForgejoActionSecret)
	if !ok {
		return nil, fmt.Errorf("expected a ForgejoActionSecret object but got %T", obj)
	}
	forgejoactionsecretlog.Info("Validation for ForgejoActionSecret upon creation", "name", actionSecret.GetName())

	return nil, toInvalid(actionSecret, validateExactlyOneTarget(actionSecret))
}

// ValidateUpdate implements webhook.CustomValidator so a webhook will be registered for the type ForgejoActionSecret.
func (v *ForgejoActionSecretCustomValidator) ValidateUpdate(_ context.Context, oldObj, newObj runtime.Object) (admission.Warnings, error) {
	oldSecret, ok := oldObj.(*forgejoschrankedev1alpha1.ForgejoActionSecret)
	if !ok {
		return nil, fmt.Errorf("expected a ForgejoActionSecret object for the oldObj but got %T", oldObj)
	}
	newSecret, ok := newObj.(*forgejoschrankedev1alpha1.ForgejoActionSecret)
	if !ok {
		return nil, fmt.Errorf("expected a ForgejoActionSecret object for the newObj but got %T", newObj)
	}
	forgejoactionsecretlog.Info("Validation for ForgejoActionSecret upon update", "name", newSecret.GetName())

	allErrs := validateExactlyOneTarget(newSecret)
	if len(allErrs) == 0 && actionSecretTargetKey(oldSecret) != actionSecretTargetKey(newSecret) {
		allErrs = append(allErrs, field.Forbidden(field.NewPath("spec"),
			"organizationRef, repositoryRef, and repository are immutable; delete and recreate the "+
				"ForgejoActionSecret to move the secret to a different organization or repository"))
	}
	return nil, toInvalid(newSecret, allErrs)
}

// ValidateDelete implements webhook.CustomValidator so a webhook will be registered for the type ForgejoActionSecret.
// Nothing to validate on deletion.
func (v *ForgejoActionSecretCustomValidator) ValidateDelete(_ context.Context, _ runtime.Object) (admission.Warnings, error) {
	return nil, nil
}

// validateExactlyOneTarget checks that exactly one of spec.organizationRef,
// spec.repositoryRef, or spec.repository is set.
func validateExactlyOneTarget(actionSecret *forgejoschrankedev1alpha1.ForgejoActionSecret) field.ErrorList {
	specPath := field.NewPath("spec")
	spec := actionSecret.Spec

	var set []string
	if spec.OrganizationRef != nil {
		set = append(set, "organizationRef")
	}
	if spec.RepositoryRef != nil {
		set = append(set, "repositoryRef")
	}
	if spec.Repository != nil {
		set = append(set, "repository")
	}

	switch len(set) {
	case 1:
		return nil
	case 0:
		return field.ErrorList{field.Required(specPath,
			"exactly one of organizationRef, repositoryRef, or repository must be set")}
	default:
		return field.ErrorList{field.Invalid(specPath, set,
			"exactly one of organizationRef, repositoryRef, or repository must be set")}
	}
}

// actionSecretTargetKey renders an action secret's target as a string with
// every namespace defaulted the same way the controller resolves it, so
// spelling out the object's own namespace explicitly (or dropping it) isn't
// mistaken for a retarget.
func actionSecretTargetKey(actionSecret *forgejoschrankedev1alpha1.ForgejoActionSecret) string {
	spec := actionSecret.Spec
	orDefault := func(ns string) string {
		if ns == "" {
			return actionSecret.Namespace
		}
		return ns
	}
	switch {
	case spec.OrganizationRef != nil:
		return fmt.Sprintf("organization:%s/%s", orDefault(spec.OrganizationRef.Namespace), spec.OrganizationRef.Name)
	case spec.RepositoryRef != nil:
		return fmt.Sprintf("repositoryRef:%s/%s", orDefault(spec.RepositoryRef.Namespace), spec.RepositoryRef.Name)
	case spec.Repository != nil:
		return fmt.Sprintf("repository:%s/%s:%s", orDefault(spec.Repository.OrganizationRef.Namespace),
			spec.Repository.OrganizationRef.Name, spec.Repository.Name)
	default:
		return ""
	}
}

// toInvalid wraps field errors in the standard Invalid API status error, or
// returns nil if there are none.
func toInvalid(actionSecret *forgejoschrankedev1alpha1.ForgejoActionSecret, allErrs field.ErrorList) error {
	if len(allErrs) == 0 {
		return nil
	}
	return apierrors.NewInvalid(
		forgejoschrankedev1alpha1.GroupVersion.WithKind("ForgejoActionSecret").GroupKind(),
		actionSecret.Name, allErrs)
}
