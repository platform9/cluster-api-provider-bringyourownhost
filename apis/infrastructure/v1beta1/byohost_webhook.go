// Copyright 2021 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta1

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"

	v1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/platform9/cluster-api-provider-bringyourownhost/common/identity"
)

//+kubebuilder:webhook:path=/validate-infrastructure-cluster-x-k8s-io-v1beta1-byohost,mutating=false,failurePolicy=fail,sideEffects=None,groups=infrastructure.cluster.x-k8s.io,resources=byohosts;byohosts/status,verbs=create;update;delete,versions=v1beta1,name=vbyohost.kb.io,admissionReviewVersions={v1,v1beta1}

// +k8s:deepcopy-gen=false
// ByoHostValidator validates ByoHosts
type ByoHostValidator struct {
	Client  client.Client
	Decoder admission.Decoder

	// ClusterLabelUsers are the usernames that may change the cluster labels
	// of an existing ByoHost, and nothing else on it.
	ClusterLabelUsers []string
}

// The byoh-controller-manager's namespace differs by deployment: "byoh-system" is the OSS
// default (config/default, e2e), "kaapi" is the PF9 production deployment. Both identities
// are allowlisted to bypass the per-agent host-ownership check below.
const (
	kaapiManagerServiceAccount      = "system:serviceaccount:kaapi:byoh-controller-manager"
	byohSystemManagerServiceAccount = "system:serviceaccount:byoh-system:byoh-controller-manager"

	// podNamespaceEnv names the environment variable that holds the namespace the
	// manager runs in.
	podNamespaceEnv = "POD_NAMESPACE"

	// Paths of the Secret references in a ByoHost spec, as the webhook reports them.
	bootstrapRefPath      = "spec.bootstrapSecret"
	installationRefPath   = "spec.installationSecret"
	uninstallationRefPath = "spec.uninstallationSecret"
)

// managerServiceAccounts returns the usernames of the manager: the two fixed
// deployments and, when the namespace is known, the ServiceAccount in the
// namespace the manager runs in.
func managerServiceAccounts() map[string]struct{} {
	accounts := map[string]struct{}{
		kaapiManagerServiceAccount:      {},
		byohSystemManagerServiceAccount: {},
	}

	namespace := os.Getenv(podNamespaceEnv)
	if namespace != "" {
		accounts["system:serviceaccount:"+namespace+":byoh-controller-manager"] = struct{}{}
	}

	return accounts
}

// clusterctl move runs as cluster admin, which can approve any CSR anyway
const clusterAdminGroup = "system:masters"

// Precompile email-like regex for efficiency. It matches "user@example.com" and
// the "<du>:user@example.com" format given to PCD-K users by oidc-proxy
var emailLikeUserRegex = regexp.MustCompile(`^([a-zA-Z0-9.-]+:)?[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}$`)

// nolint: gocritic // hugeParam: admission.Handler requires Request by value.
// Handle handles all the requests for ByoHost resource
func (v *ByoHostValidator) Handle(ctx context.Context, req admission.Request) admission.Response {
	var response admission.Response

	switch req.Operation {
	case v1.Create, v1.Update:
		if v.isClusterLabelUser(req.UserInfo.Username) {
			response = v.handleClusterLabelUser(&req)
		} else {
			response = v.handleCreateUpdate(&req)
		}
	case v1.Delete:
		response = v.handleDelete(ctx, &req)
	default:
		response = admission.Allowed("")
	}
	return response
}

func (v *ByoHostValidator) handleCreateUpdate(req *admission.Request) admission.Response {
	byoHost := &ByoHost{}
	err := v.Decoder.Decode(*req, byoHost)
	if err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	userName := req.UserInfo.Username
	// allow manager service account to patch ByoHost
	if _, ok := managerServiceAccounts()[userName]; ok {
		return admission.Allowed("")
	}

	// A host certificate never takes the paths below: its tail could look like
	// an email address, and its group membership must not widen what it may do.
	if !identity.HasPrefix(userName) {
		if slices.Contains(req.UserInfo.Groups, clusterAdminGroup) {
			return admission.Allowed("")
		}

		// allow users with email-like usernames
		if emailLikeUserRegex.MatchString(userName) {
			return admission.Allowed("")
		}

		// TODO: remove once every agent authenticates with a host certificate.
		// Agents that still use the token-based flow authenticate as the "byoh"
		// ServiceAccount, which is only trusted in the ByoHost's own namespace.
		if isByohServiceAccountIn(userName, byoHost.Namespace) {
			return admission.Allowed("")
		}
	}

	// The tenant namespace and host name come from the authenticated identity,
	// not from the object that issued the certificate, which may be gone by
	// now. The tenant namespace is compared with the namespace of the admission
	// request, because the object body is controlled by the requester.
	hostIdentity, err := identity.Parse(userName)
	if err != nil {
		return admission.Denied(fmt.Sprintf("%s is not a valid agent username: %s", userName, err.Error()))
	}

	if hostIdentity.TenantNamespace != req.Namespace {
		return admission.Denied(fmt.Sprintf("%s cannot create/update resource %s", userName, byoHost.Name))
	}

	switch req.Operation {
	case v1.Create:
		// A new host is named after its identity, so the name must match the
		// identity of the requester.
		if hostIdentity.ByoHostName() != byoHost.Name {
			return admission.Denied(fmt.Sprintf("%s cannot create resource %s", userName, byoHost.Name))
		}

		// The manager reads and deletes the Secrets these name, so a host must
		// not choose them.
		if path, set := secretReferenceSet(&ByoHostSpec{}, &byoHost.Spec); set {
			return admission.Denied(fmt.Sprintf("%s cannot set %s on create of resource %s", userName, path, byoHost.Name))
		}

		// The manager picks the host of a ByoMachine by this label, so a host
		// must not set it.
		if _, ok := byoHost.Labels[AttachedByoMachineLabel]; ok {
			return admission.Denied(fmt.Sprintf("%s cannot set label %s on create of resource %s", userName, AttachedByoMachineLabel, byoHost.Name))
		}
	case v1.Update:
		// The requester controls the new object, so authorize against the
		// identity stored on the existing host instead.
		oldHost := &ByoHost{}
		err = v.Decoder.DecodeRaw(req.OldObject, oldHost)
		if err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		if oldHost.Spec.Identity != userName {
			return admission.Denied(fmt.Sprintf("%s cannot update resource %s", userName, byoHost.Name))
		}

		if path, set := secretReferenceSet(&oldHost.Spec, &byoHost.Spec); set {
			return admission.Denied(fmt.Sprintf("%s cannot change %s of resource %s", userName, path, byoHost.Name))
		}

		if attachedMachineLabelSet(oldHost.Labels, byoHost.Labels) {
			return admission.Denied(fmt.Sprintf("%s cannot change label %s of resource %s", userName, AttachedByoMachineLabel, byoHost.Name))
		}
	}

	return admission.Allowed("")
}

// isClusterLabelUser reports whether userName is a configured cluster label
// user. A host certificate never is, so its checks cannot be bypassed.
func (v *ByoHostValidator) isClusterLabelUser(userName string) bool {
	return !identity.HasPrefix(userName) && slices.Contains(v.ClusterLabelUsers, userName)
}

// handleClusterLabelUser allows an update that changes only the cluster
// labels, because the caller reserves and releases hosts through them. Any other
// request is denied, as the caller is not a host and has no other claim.
func (v *ByoHostValidator) handleClusterLabelUser(req *admission.Request) admission.Response {
	byoHost := &ByoHost{}
	err := v.Decoder.Decode(*req, byoHost)
	if err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}

	userName := req.UserInfo.Username
	if req.Operation != v1.Update {
		return admission.Denied(fmt.Sprintf("%s cannot create resource %s", userName, byoHost.Name))
	}

	oldHost := &ByoHost{}
	err = v.Decoder.DecodeRaw(req.OldObject, oldHost)
	if err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}

	if !onlyClusterLabelsChanged(oldHost, byoHost) {
		return admission.Denied(fmt.Sprintf("%s can only change labels %s and %s of resource %s", userName, ClusterLabel, ClusterLabelCP, byoHost.Name))
	}

	return admission.Allowed("")
}

// onlyClusterLabelsChanged reports whether newHost differs from oldHost in
// nothing but the cluster labels. It compares the fields a client can write.
func onlyClusterLabelsChanged(oldHost, newHost *ByoHost) bool {
	oldLabels := withoutClusterLabels(oldHost.Labels)
	newLabels := withoutClusterLabels(newHost.Labels)

	return equality.Semantic.DeepEqual(oldHost.Spec, newHost.Spec) &&
		equality.Semantic.DeepEqual(oldHost.Status, newHost.Status) &&
		equality.Semantic.DeepEqual(oldLabels, newLabels) &&
		equality.Semantic.DeepEqual(oldHost.Annotations, newHost.Annotations) &&
		equality.Semantic.DeepEqual(oldHost.Finalizers, newHost.Finalizers) &&
		equality.Semantic.DeepEqual(oldHost.OwnerReferences, newHost.OwnerReferences)
}

// withoutClusterLabels returns a copy of labels without the cluster labels.
func withoutClusterLabels(labels map[string]string) map[string]string {
	rest := make(map[string]string, len(labels))
	for key, value := range labels {
		if key != ClusterLabel && key != ClusterLabelCP {
			rest[key] = value
		}
	}

	return rest
}

// secretReferenceSet returns the path of the first Secret reference that
// newSpec sets to a value other than the one in oldSpec, and whether there is
// one. Clearing a reference is not a change, because the agent clears them
// itself. An empty oldSpec makes every reference set in newSpec a change.
func secretReferenceSet(oldSpec, newSpec *ByoHostSpec) (path string, set bool) {
	switch {
	case secretReferenceChanged(oldSpec.BootstrapSecret, newSpec.BootstrapSecret):
		return bootstrapRefPath, true
	case secretReferenceChanged(oldSpec.InstallationSecret, newSpec.InstallationSecret):
		return installationRefPath, true
	case secretReferenceChanged(oldSpec.UninstallationSecret, newSpec.UninstallationSecret):
		return uninstallationRefPath, true
	}

	return "", false
}

// attachedMachineLabelSet reports whether newLabels sets the attached machine
// label to a value other than the one in oldLabels. Removing the label is not
// a change, because the agent removes it when it cleans up the host.
func attachedMachineLabelSet(oldLabels, newLabels map[string]string) bool {
	newValue, ok := newLabels[AttachedByoMachineLabel]
	if !ok {
		return false
	}

	oldValue, oldOK := oldLabels[AttachedByoMachineLabel]

	return !oldOK || oldValue != newValue
}

func secretReferenceChanged(oldRef, newRef *corev1.ObjectReference) bool {
	if newRef == nil {
		return false
	}

	return oldRef == nil || *oldRef != *newRef
}

// isByohServiceAccountIn reports whether userName is the "byoh" ServiceAccount
// of the given namespace. Segments are compared whole, because a substring
// match would also accept names such as "byoh-other".
func isByohServiceAccountIn(userName, namespace string) bool {
	segments := strings.Split(userName, ":")
	if len(segments) != 4 { //nolint: mnd
		return false
	}

	return segments[0] == "system" &&
		segments[1] == "serviceaccount" &&
		segments[2] == namespace &&
		segments[3] == "byoh"
}

func (v *ByoHostValidator) handleDelete(ctx context.Context, req *admission.Request) admission.Response {
	byoHost := &ByoHost{}
	err := v.Decoder.DecodeRaw(req.OldObject, byoHost)
	if err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}

	// A host certificate may only delete its own ByoHost.
	if userName := req.UserInfo.Username; identity.HasPrefix(userName) {
		hostIdentity, parseErr := identity.Parse(userName)
		if parseErr != nil {
			return admission.Denied(fmt.Sprintf("%s is not a valid agent username: %s", userName, parseErr.Error()))
		}

		if hostIdentity.TenantNamespace != req.Namespace || byoHost.Spec.Identity != userName {
			return admission.Denied(fmt.Sprintf("%s cannot delete resource %s", userName, byoHost.Name))
		}
	}

	if byoHost.Status.MachineRef != nil {
		// allow webhook to delete ByoHost when MachineRef is assigned but respective byoMachine doesn't exist
		byoMachine := byoHost.Status.MachineRef.Name

		// Fetch the ByoMachine instance
		byoMachineObj := &ByoMachine{}
		err = v.Client.Get(ctx, client.ObjectKey{
			Name:      byoMachine,
			Namespace: byoHost.Namespace,
		}, byoMachineObj)
		if err != nil {
			if apierrors.IsNotFound(err) {
				return admission.Allowed("")
			}
			return admission.Errored(http.StatusInternalServerError, err)
		}

		return admission.Denied("cannot delete ByoHost when MachineRef is assigned")
	}
	return admission.Allowed("")
}

//+kubebuilder:webhook:path=/mutate-infrastructure-cluster-x-k8s-io-v1beta1-byohost,mutating=true,failurePolicy=fail,sideEffects=None,groups=infrastructure.cluster.x-k8s.io,resources=byohosts,verbs=create,versions=v1beta1,name=mbyohost.kb.io,admissionReviewVersions=v1

// +k8s:deepcopy-gen=false
// ByoHostIdentityStamper records which certificate identity may act as a host,
// taken from whoever authenticated the creating request. Renewal is authorized
// against that record, so it must come from the request and never from the
// object body, unless a cluster admin creates the host (clusterctl move).
//
// It is a spec field rather than a status one because the API server drops the
// status stanza on create, so a webhook cannot stamp status at creation time.
type ByoHostIdentityStamper struct {
	Decoder admission.Decoder
}

// Handle implements admission.Handler.
// nolint: gocritic // hugeParam: admission.Handler requires Request by value.
func (s *ByoHostIdentityStamper) Handle(_ context.Context, req admission.Request) admission.Response {
	if req.Operation != v1.Create {
		return admission.Allowed("")
	}

	byoHost := &ByoHost{}
	if err := s.Decoder.Decode(req, byoHost); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}

	// Only a host certificate gets stamped. An operator or the manager creates
	// hosts under its own identity, which names no host and would make the
	// record meaningless. A caller that is not a host or a cluster admin must
	// also not be able to plant an identity of its own, because renewal is
	// authorized against it.
	if _, err := identity.Parse(req.UserInfo.Username); err != nil {
		if byoHost.Spec.Identity == "" {
			return admission.Allowed("")
		}
		// keep the identity on clusterctl move, the agent needs it
		if slices.Contains(req.UserInfo.Groups, clusterAdminGroup) {
			return admission.Allowed("")
		}

		byoHost.Spec.Identity = ""
		marshaled, err := json.Marshal(byoHost)
		if err != nil {
			return admission.Errored(http.StatusInternalServerError, err)
		}

		return admission.PatchResponseFromRaw(req.Object.Raw, marshaled)
	}

	byoHost.Spec.Identity = req.UserInfo.Username

	marshaled, err := json.Marshal(byoHost)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}

	return admission.PatchResponseFromRaw(req.Object.Raw, marshaled)
}
