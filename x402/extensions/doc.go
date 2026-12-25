// Package extensions maps Aether's existing settlement primitives onto
// standard x402 v2 extension envelopes.
//
// Three bindings live here:
//
//   - escrowed-settlement: x/escrow jobs, milestones, arbiter and seller bonds
//     (docs/x402/extensions/escrowed-settlement.md)
//   - spending-policy: x/accountauth session keys and guardian thresholds,
//     capped send grants, and owner-signed mandates
//     (docs/x402/extensions/spending-policy.md)
//   - work-scheme: the job board's post, offer, hire, delivery and ruling
//     (docs/x402/extensions/work-scheme.md)
//
// Validators fail closed: unknown fields, malformed amounts, addresses
// that are not aether1, and a network other than cosmos:<chain-id> are
// refused. Mappers are bidirectional between the extension JSON and the
// Aether message parameters a client would sign. Nothing here talks to
// a node or changes consensus.
package extensions
