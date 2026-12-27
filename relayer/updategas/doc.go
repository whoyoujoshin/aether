// Package updategas holds a measurement, not code: its test reports how
// much gas an IBC client update uses as the followed chain's validator
// set grows, which is what cmd/outbound's and cmd/inbound's --max-gas
// and --fee-reserve-updates defaults are judged against
// (docs/RELAYER-GAS.md). Nothing imports it.
package updategas
