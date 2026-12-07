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
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	forgejoschrankedev1alpha1 "github.com/theodor-franke/forgejo-operator/api/v1alpha1"
)

// Like the ForgejoOrganization specs, these go through the real admission
// chain over TLS. The validator never looks referenced objects up, so the
// organizations/repositories named here don't need to exist.
var _ = Describe("ForgejoActionSecret Webhook", func() {
	newActionSecret := func(namespace string) *forgejoschrankedev1alpha1.ForgejoActionSecret {
		return &forgejoschrankedev1alpha1.ForgejoActionSecret{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("secret-%d", nextTestID()), Namespace: namespace},
			Spec: forgejoschrankedev1alpha1.ForgejoActionSecretSpec{
				Name: "DOCKER_PASSWORD",
				ValueFrom: forgejoschrankedev1alpha1.ValueFromSecret{
					SecretName:      "docker-password",
					SecretNamespace: namespace,
					Key:             "value",
				},
			},
		}
	}
	orgRef := func() *forgejoschrankedev1alpha1.OrganizationRef {
		return &forgejoschrankedev1alpha1.OrganizationRef{Name: "acme"}
	}
	repoRef := func() *forgejoschrankedev1alpha1.RepositoryRef {
		return &forgejoschrankedev1alpha1.RepositoryRef{Name: "app"}
	}
	repoByName := func() *forgejoschrankedev1alpha1.ActionSecretRepository {
		return &forgejoschrankedev1alpha1.ActionSecretRepository{
			OrganizationRef: forgejoschrankedev1alpha1.OrganizationRef{Name: "acme"},
			Name:            "app",
		}
	}

	expectInvalid := func(err error, substr string) {
		Expect(err).To(HaveOccurred())
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err.Error()).To(ContainSubstring(substr))
	}

	Context("When creating a ForgejoActionSecret", func() {
		It("admits it with only spec.organizationRef set", func() {
			s := newActionSecret(newTestNamespace())
			s.Spec.OrganizationRef = orgRef()
			Expect(k8sClient.Create(ctx, s)).To(Succeed())
		})

		It("admits it with only spec.repositoryRef set", func() {
			s := newActionSecret(newTestNamespace())
			s.Spec.RepositoryRef = repoRef()
			Expect(k8sClient.Create(ctx, s)).To(Succeed())
		})

		It("admits it with only spec.repository set", func() {
			s := newActionSecret(newTestNamespace())
			s.Spec.Repository = repoByName()
			Expect(k8sClient.Create(ctx, s)).To(Succeed())
		})

		It("rejects it when no target is set", func() {
			s := newActionSecret(newTestNamespace())
			expectInvalid(k8sClient.Create(ctx, s), "exactly one of organizationRef, repositoryRef, or repository")
		})

		DescribeTable("rejects it when more than one target is set",
			func(org, ref, byName bool) {
				s := newActionSecret(newTestNamespace())
				if org {
					s.Spec.OrganizationRef = orgRef()
				}
				if ref {
					s.Spec.RepositoryRef = repoRef()
				}
				if byName {
					s.Spec.Repository = repoByName()
				}
				expectInvalid(k8sClient.Create(ctx, s), "exactly one of organizationRef, repositoryRef, or repository")
			},
			Entry("organizationRef + repositoryRef", true, true, false),
			Entry("organizationRef + repository", true, false, true),
			Entry("repositoryRef + repository", false, true, true),
			Entry("all three", true, true, true),
		)
	})

	Context("When updating a ForgejoActionSecret", func() {
		It("admits changes that keep the same target", func() {
			ns := newTestNamespace()
			s := newActionSecret(ns)
			s.Spec.RepositoryRef = repoRef()
			Expect(k8sClient.Create(ctx, s)).To(Succeed())

			By("changing a non-target field")
			s.Spec.ValueFrom.Key = "other"
			Expect(k8sClient.Update(ctx, s)).To(Succeed())

			By("spelling out the object's own namespace, which resolves to the same target")
			s.Spec.RepositoryRef.Namespace = ns
			Expect(k8sClient.Update(ctx, s)).To(Succeed())
		})

		It("rejects switching from an organization to a repository", func() {
			s := newActionSecret(newTestNamespace())
			s.Spec.OrganizationRef = orgRef()
			Expect(k8sClient.Create(ctx, s)).To(Succeed())

			s.Spec.OrganizationRef = nil
			s.Spec.RepositoryRef = repoRef()
			expectInvalid(k8sClient.Update(ctx, s), "immutable")
		})

		It("rejects pointing spec.repositoryRef at a different ForgejoRepository", func() {
			s := newActionSecret(newTestNamespace())
			s.Spec.RepositoryRef = repoRef()
			Expect(k8sClient.Create(ctx, s)).To(Succeed())

			s.Spec.RepositoryRef.Name = "other-app"
			expectInvalid(k8sClient.Update(ctx, s), "immutable")
		})

		It("rejects renaming the repository in spec.repository", func() {
			s := newActionSecret(newTestNamespace())
			s.Spec.Repository = repoByName()
			Expect(k8sClient.Create(ctx, s)).To(Succeed())

			s.Spec.Repository.Name = "other-app"
			expectInvalid(k8sClient.Update(ctx, s), "immutable")
		})

		It("rejects moving spec.organizationRef to another namespace", func() {
			s := newActionSecret(newTestNamespace())
			s.Spec.OrganizationRef = orgRef()
			Expect(k8sClient.Create(ctx, s)).To(Succeed())

			s.Spec.OrganizationRef.Namespace = newTestNamespace()
			expectInvalid(k8sClient.Update(ctx, s), "immutable")
		})

		It("rejects an update that adds a second target", func() {
			s := newActionSecret(newTestNamespace())
			s.Spec.OrganizationRef = orgRef()
			Expect(k8sClient.Create(ctx, s)).To(Succeed())

			s.Spec.Repository = repoByName()
			expectInvalid(k8sClient.Update(ctx, s), "exactly one of organizationRef, repositoryRef, or repository")
		})
	})
})
