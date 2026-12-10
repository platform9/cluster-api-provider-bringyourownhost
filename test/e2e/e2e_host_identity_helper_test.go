// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// nolint: testpackage
package e2e

import (
	"context"
	"fmt"
	"io"
	"strings"

	authorizationv1 "k8s.io/api/authorization/v1"
	certv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// managerPodNamePrefix is the name prefix of the manager pods in every deployment of the suite.
	managerPodNamePrefix = "byoh-controller-manager"
	// managerContainerName is the container of the manager pod that runs the controllers.
	managerContainerName = "manager"
)

// signedCertificate returns the certificate that the signer issued for the named request. It fails
// until the signer has issued one.
func signedCertificate(ctx context.Context, adminClient client.Client, csrName string) ([]byte, error) {
	csr := &certv1.CertificateSigningRequest{}
	if err := adminClient.Get(ctx, client.ObjectKey{Name: csrName}, csr); err != nil {
		return nil, fmt.Errorf("get CSR %s: %w", csrName, err)
	}
	if len(csr.Status.Certificate) == 0 {
		return nil, fmt.Errorf("CSR %s has no certificate yet", csrName)
	}

	return csr.Status.Certificate, nil
}

// hostAllowed asks the API server whether the user of host may do what attrs describe.
func hostAllowed(ctx context.Context, host kubernetes.Interface, attrs *authorizationv1.ResourceAttributes) (bool, error) {
	review, err := host.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: attrs},
	}, metav1.CreateOptions{})
	if err != nil {
		return false, fmt.Errorf("create SelfSubjectAccessReview: %w", err)
	}

	return review.Status.Allowed, nil
}

// managerLogsSince returns the log lines the manager wrote since the given time. The manager pod is
// found by name in any namespace, because the namespace differs by deployment. Pods that cannot be read
// are skipped, so an empty result means no line was read and callers must check for that.
func managerLogsSince(ctx context.Context, clientSet kubernetes.Interface, since metav1.Time) (string, error) {
	pods, err := clientSet.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("list pods: %w", err)
	}

	var logs strings.Builder
	for i := range pods.Items {
		pod := &pods.Items[i]
		if !strings.HasPrefix(pod.Name, managerPodNamePrefix) {
			continue
		}

		options := &corev1.PodLogOptions{SinceTime: &since}
		for j := range pod.Spec.Containers {
			if pod.Spec.Containers[j].Name == managerContainerName {
				options.Container = managerContainerName
			}
		}

		stream, streamErr := clientSet.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, options).Stream(ctx)
		if streamErr != nil {
			continue
		}
		content, readErr := io.ReadAll(stream)
		_ = stream.Close()
		if readErr != nil {
			return "", fmt.Errorf("read logs of pod %s/%s: %w", pod.Namespace, pod.Name, readErr)
		}
		logs.Write(content)
	}

	return logs.String(), nil
}

// logLinesContaining returns the lines of logs that contain every one of the given substrings.
func logLinesContaining(logs string, substrings ...string) []string {
	var matching []string
	for _, line := range strings.Split(logs, "\n") {
		found := true
		for _, substring := range substrings {
			found = found && strings.Contains(line, substring)
		}
		if found {
			matching = append(matching, line)
		}
	}

	return matching
}
