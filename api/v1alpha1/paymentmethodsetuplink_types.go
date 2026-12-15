// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// PaymentMethodSetupLinkSpec defines which payment method a setup link is
// for.
type PaymentMethodSetupLinkSpec struct {
	// PaymentMethodRef names the Hosted PaymentMethod, in the same
	// namespace, whose instrument the link collects.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="paymentMethodRef can't be changed"
	PaymentMethodRef PaymentMethodSetupLinkPaymentMethodRef `json:"paymentMethodRef"`
}

// PaymentMethodSetupLinkPaymentMethodRef references a PaymentMethod in the
// same namespace.
type PaymentMethodSetupLinkPaymentMethodRef struct {
	// Name is the name of the PaymentMethod.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// PaymentMethodSetupLinkStatus is the provider-hosted page, once the
// provider has one.
type PaymentMethodSetupLinkStatus struct {
	// URL is the page's link. Anyone holding it can add an instrument to
	// the payment method until it expires, so clients show it only to the
	// person adding the instrument. It can't charge anything or show
	// anything about the account beyond what the provider's page shows.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=4096
	// +kubebuilder:validation:XValidation:rule="self.startsWith('https://')",message="url must be an https link"
	URL string `json:"url,omitempty"`

	// ExpiresAt is when the link stops working. While the payment method
	// is still waiting for an instrument, the provider replaces an expired
	// link with a new one.
	//
	// +kubebuilder:validation:Optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`
}

// PaymentMethodSetupLink holds the link to a provider-hosted page where
// the person enters a Hosted payment method's instrument (for Stripe, a
// Checkout session in setup mode).
//
// It's a resource of its own, rather than a field on PaymentMethod,
// because anyone holding the link can attach an instrument. Reading it is
// granted with the permission to create payment methods, not with the
// permission to view billing, so a read-only billing user can't use it.
//
// Billing creates one, named after the payment method and owned by it,
// when a Hosted payment method is created, and deletes it once the payment
// method is Active or Failed, so a used link doesn't linger. The provider
// writes the link and its expiry to status.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Payment Method",type=string,JSONPath=`.spec.paymentMethodRef.name`
// +kubebuilder:printcolumn:name="Expires",type=date,JSONPath=`.status.expiresAt`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:metadata:annotations="discovery.miloapis.com/parent-contexts=Organization"
// +genclient
type PaymentMethodSetupLink struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PaymentMethodSetupLinkSpec   `json:"spec,omitempty"`
	Status PaymentMethodSetupLinkStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// PaymentMethodSetupLinkList contains a list of PaymentMethodSetupLink.
type PaymentMethodSetupLinkList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PaymentMethodSetupLink `json:"items"`
}

func init() {
	SchemeBuilder.Register(&PaymentMethodSetupLink{}, &PaymentMethodSetupLinkList{})
}
