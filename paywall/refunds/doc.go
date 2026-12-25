// Package refunds is an opt-in, seller-side refund of a paid call that
// failed. A buyer presents the signed receipt the paywall issued; the
// seller verifies it, checks the payment, and (when configured to pay
// automatically) sends the receipt's amount back to the payer.
//
// Nothing here runs unless the seller turns it on. Existing paywall and
// gateway processes that leave refunds off keep their current behaviour:
// a 5xx still releases a memo or exact payment so the buyer can retry,
// and prepaid and pull still reverse the charge themselves.
//
// The refund is a separate bank send. It does not reverse the original
// transaction, and it is not a chain rule.
package refunds
