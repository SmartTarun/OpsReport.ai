// Package bundle defines the Release Bundle: the immutable, content-addressed
// object that ties an application release to its infrastructure state and to
// signed proof that pre-flight policy passed.
//
// The bundle digest is sha256 over the RFC 8785 canonical form of the
// Manifest. Policy attestations are DSSE-signed in-toto statements whose
// subject is that digest, so changing any manifest byte invalidates every
// attestation. Apply-time facts (lock ids, post-apply state) never enter the
// manifest; they live in execution records (package execrecord) that point
// at the bundle digest.
package bundle
