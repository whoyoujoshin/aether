import { api, BudgetBound, SecurityBudget } from "../api";
import { AddressLink } from "../components/Hash";
import { duration, int } from "../format";
import { useApi } from "../hooks";

// The security budget (cmd/explorer/security_budget.go): what renting
// enough CPUs to take over two thirds of the voting power through the
// seat rule would cost. Every number here comes from /api/security-budget;
// the page only formats them. It is an estimate of a rental bill and says
// so before any figure.

const SEAT_RULE = "https://github.com/whoyoujoshin/aether/blob/main/docs/SEAT-RULE.md";
const DATA_FILE = "https://github.com/whoyoujoshin/aether/blob/main/cmd/explorer/security_budget_data.json";

/** Hashes per second as "1.25 MH/s". */
function rate(h: number): string {
  if (!Number.isFinite(h) || h <= 0) return "0 H/s";
  if (h >= 1e9) return `${(h / 1e9).toFixed(2)} GH/s`;
  if (h >= 1e6) return `${(h / 1e6).toFixed(2)} MH/s`;
  if (h >= 1e3) return `${(h / 1e3).toFixed(1)} kH/s`;
  return `${h.toFixed(0)} H/s`;
}

/** US dollars, to two figures' worth of honesty: "$1,240", "$38", "$0.42". */
function usd(v: number): string {
  if (!Number.isFinite(v)) return "—";
  if (v >= 100) return `$${Math.round(v).toLocaleString("en-US")}`;
  if (v >= 10) return `$${v.toFixed(0)}`;
  return `$${v.toFixed(2)}`;
}

function perVcpuHour(v: number): string {
  return `$${v.toFixed(4)}`;
}

function percent(r: number): string {
  return `${(r * 100).toFixed(0)}%`;
}

function Ext({ href, children }: { href: string; children: React.ReactNode }) {
  return (
    <a href={href} target="_blank" rel="noopener noreferrer">
      {children}
    </a>
  );
}

function Bound({
  title,
  sub,
  b,
  halt,
  honestLabel,
  measured,
  children,
}: {
  title: string;
  sub: string;
  b: BudgetBound;
  halt: BudgetBound;
  honestLabel: string;
  measured: boolean;
  children?: React.ReactNode;
}) {
  return (
    <div className="card card-pad budget-bound">
      <div className="eyebrow">{title} · control, over two thirds</div>
      <div className="budget-hardware">{b.hardware}</div>
      <div className="budget-usd">
        {measured ? usd(b.usd) : "—"}
        {b.placeholder && <span className="budget-flag">placeholder price</span>}
        {b.priceStale && <span className="budget-flag">price read {b.priceAgeDays >= 0 ? `${b.priceAgeDays} days ago` : "at an unknown date"}</span>}
      </div>
      {!measured && <div className="budget-sub">No hash rate measured: no seated miner did any work in these epochs.</div>}
      <div className="budget-sub">{sub}</div>
      {measured && (
        <div className="budget-sub">
          To stop blocks instead (over one third): <strong className="mono">{usd(halt.usd)}</strong>, {int(halt.vcpus)} vCPUs
          for {halt.epochs} epochs.
        </div>
      )}
      {measured && children}
      <div className="budget-formula mono">{b.formula}</div>
      <div className="budget-inputs">
        <div>
          <span>{honestLabel}</span>
          <span className="mono">{rate(b.honestHashesPerSecond)}</span>
        </div>
        <div>
          <span>
            Attacker's hash rate (2×{b.margin !== 1 ? ` × ${b.margin}` : ""})
          </span>
          <span className="mono">{rate(b.attackerHashesPerSecond)}</span>
        </div>
        <div>
          <span>
            Hash rate per vCPU <span className="faint">measured {b.hashRateMeasured}</span>
          </span>
          <span className="mono">{int(b.hashesPerSecondPerVcpu)} H/s</span>
        </div>
        <div>
          <span>vCPUs to rent</span>
          <span className="mono">{int(b.vcpus)}</span>
        </div>
        <div>
          <span>
            Price per vCPU-hour{" "}
            <span className="faint">
              {b.provider} {b.instance}, {b.priceKind}, checked {b.priceChecked}
            </span>
          </span>
          <span className="mono">{perVcpuHour(b.usdPerVcpuHour)}</span>
        </div>
        <div>
          <span>
            Time <span className="faint">{b.epochs} epochs</span>
          </span>
          <span className="mono">{duration(b.hours * 3600)}</span>
        </div>
      </div>
    </div>
  );
}

/** Seated hash rate per finished epoch, oldest on the left. */
function EpochBars({ budget }: { budget: SecurityBudget }) {
  const epochs = [...budget.hashRate.epochs].reverse();
  if (epochs.length < 2) return null;
  const top = Math.max(...epochs.map((e) => e.seatedHashesPerSecond), 1);
  const hr = budget.hashRate;
  return (
    <div className="budget-chart">
      <div className="budget-chart-label">
        <span>Seated hash rate per epoch · epochs {int(epochs[0].epoch)}–{int(epochs[epochs.length - 1].epoch)}</span>
        <span className="faint mono">peak {rate(top)}</span>
      </div>
      <div className="budget-bars" role="img" aria-label={`Seated hash rate for ${epochs.length} epochs, peak ${rate(top)}`}>
        {epochs.map((e) => {
          const low = e.epoch >= hr.lowFirstEpoch && e.epoch <= hr.lowLastEpoch && hr.lowHashesPerSecond < hr.seatedHashesPerSecond;
          return (
            <span
              key={e.epoch}
              className={low ? "low" : ""}
              style={{ height: `${Math.max(2, (e.seatedHashesPerSecond / top) * 100)}%` }}
              title={`Epoch ${e.epoch}: ${rate(e.seatedHashesPerSecond)} over ${duration(e.seconds)}`}
            />
          );
        })}
      </div>
      {hr.lowHashesPerSecond < hr.seatedHashesPerSecond && (
        <div className="faint budget-chart-note">
          Marked: epochs {int(hr.lowFirstEpoch)}–{int(hr.lowLastEpoch)}, the lowest {budget.rule.windowEpochs}-epoch stretch (
          {rate(hr.lowHashesPerSecond)}), which the cheaper case uses.
        </div>
      )}
    </div>
  );
}

export default function Security() {
  const { data: b, error, loading } = useApi(() => api.securityBudget(), [], 60_000);

  return (
    <div className="page">
      <div className="page-head">
        <div>
          <h1 className="page-title">Security budget</h1>
          <div className="page-sub">
            What it would cost to rent enough CPUs to take more than two thirds of Aether's voting power.
          </div>
        </div>
      </div>

      <div className="warning-banner budget-warning">
        <strong>An estimate of a rental bill, not a guarantee.</strong> It prices rented cloud CPUs only. Hardware someone
        already owns costs almost nothing extra, and GPUs have not been measured on a discrete GPU, so a GPU attacker could
        need far less than the cheaper figure. Neither figure is a floor. Read <a href="#budget-caveats">what this leaves out</a> before quoting a number.
      </div>

      {b?.stale && (
        <div className="warning-banner">
          The node isn't answering, so these are the figures from {b.generatedAt.replace("T", " ").replace("Z", " UTC")}.
        </div>
      )}
      {error && !b && <div className="warning-banner">Couldn't read the estimate: {error}</div>}
      {loading && !b && <div className="faint">Reading the chain…</div>}

      {b && !b.applies && (
        <div className="warning-banner">
          On {b.chainId} merged-mining work also seats validators, so renting CPUs isn't the cheapest way in and the figures
          below mean little. They apply to aether-1, where only native work holds seats.
        </div>
      )}

      {b && (
        <>
          <div className="budget-bounds">
            <Bound
              title="Central estimate"
              sub={`20% over the bare minimum hash rate, on typical cloud CPUs at on-demand prices, for ${b.central.epochs} epochs.`}
              b={b.central}
              halt={b.centralHalt}
              measured={b.measured}
              honestLabel={`Seated miners' hash rate (epochs ${int(b.hashRate.firstEpoch)}–${int(b.hashRate.lastEpoch)})`}
            />
            <Bound
              title="Cheaper case"
              sub={
                b.hashRate.source === "epochs"
                  ? `Not a floor. The lowest honest hash rate of the last ${b.hashRate.lookbackDays} days${
                      b.hashRate.lookbackComplete ? "" : " that could be read"
                    }, the fastest CPU measured, the cheapest spot price, and the fewest epochs the rule allows.`
                  : "Not a floor. This node keeps no past state, so this uses the live window's hash rate, not the lowest of the last days (which may be lower), with the fastest CPU measured, the cheapest spot price, and the fewest epochs the rule allows."
              }
              b={b.low}
              halt={b.lowHalt}
              measured={b.measured}
              honestLabel={
                b.hashRate.source === "epochs"
                  ? `Lowest seated hash rate (epochs ${int(b.hashRate.lowFirstEpoch)}–${int(b.hashRate.lowLastEpoch)})`
                  : "Seated hash rate (the live window)"
              }
            >
              <div className="budget-sub">
                <span className="budget-hardware">{b.ramp.hardware}</span> Renting only what each epoch needs: <strong className="mono">{usd(b.ramp.controlUsd)}</strong> for control (
                {b.ramp.controlWork.toFixed(1)} epochs' worth of the seated miners' work, not {b.ramp.controlFlatWork}; the last
                epoch at {b.ramp.controlPeak.toFixed(1)}× their rate), <strong className="mono">{usd(b.ramp.haltUsd)}</strong> to
                stop blocks. A faster miner or a GPU lowers all of these.
              </div>
            </Bound>
          </div>

          <div className="card card-pad about-card">
            <h2 className="mine-h2">Hash rate needed</h2>
            <p className="prose">
              Only native mining work seats validators on aether-1; merged mining earns rewards but no seat. Voting power
              follows each seated miner's share of the work proved over the last {b.rule.windowEpochs} epochs. So a newcomer
              hashing at H<sub>a</sub> against seated miners hashing at H<sub>h</sub> heads for H<sub>a</sub> / (H<sub>a</sub> +
              H<sub>h</sub>) of the power. <Ext href={SEAT_RULE}>The seat rule →</Ext>
            </p>
            <div className="budget-hardware">{b.lines.hardware}</div>
            <div className="budget-inputs budget-lines">
              <div>
                <span>
                  Seated miners now, H<sub>h</sub>{" "}
                  <span className="faint">
                    {b.hashRate.source === "epochs"
                      ? `epochs ${int(b.hashRate.firstEpoch)}–${int(b.hashRate.lastEpoch)}`
                      : "the live window; this node keeps no past state"}
                  </span>
                </span>
                <span className="mono">{rate(b.hashRate.seatedHashesPerSecond)}</span>
              </div>
              <div>
                <span>
                  Over two thirds, control <span className="faint">more than 2 × H_h</span>
                </span>
                <span className="mono">{rate(b.lines.controlHashesPerSecond)}</span>
              </div>
              <div>
                <span>
                  Over one third, enough to stop blocks <span className="faint">more than H_h / 2</span>
                </span>
                <span className="mono">{rate(b.lines.haltHashesPerSecond)}</span>
              </div>
              <div>
                <span>
                  Without the largest miner{" "}
                  <span className="faint">
                    {b.hashRate.largestMiner ? (
                      <>
                        <AddressLink address={b.hashRate.largestMiner} copy={false} />, {percent(b.hashRate.largestMinerShare)} of
                        seated work
                      </>
                    ) : (
                      "none"
                    )}
                  </span>
                </span>
                <span className="mono">
                  {rate(b.hashRate.excludingLargestHashesPerSecond)}{" "}
                  <span className="faint">→ control {rate(b.lines.controlExcludingLargestHashesPerSecond)}</span>
                </span>
              </div>
              <div>
                <span>
                  All native miners <span className="faint">including those with no validator key, which hold no power</span>
                </span>
                <span className="mono">{rate(b.hashRate.allHashesPerSecond)}</span>
              </div>
            </div>
            <EpochBars budget={b} />
            {b.hashRate.source === "epochs" && !b.hashRate.lookbackComplete && (
              <p className="spread-note">
                Only {b.hashRate.epochsRead} finished epochs could be read so far, short of {b.hashRate.lookbackDays} days, so
                the lowest hash rate may be lower than shown.
              </p>
            )}
            {b.hashRate.source === "window" && (
              <p className="spread-note">
                This node keeps no past state, so no finished epoch could be read: the hash rate is the live window's, and the
                lowest of the last {b.hashRate.lookbackDays} days is unknown and may be lower.
              </p>
            )}
          </div>

          <div className="card card-pad about-card">
            <h2 className="mine-h2">Time needed</h2>
            <p className="prose">
              Power moves by at most {b.rule.entryLimitBps / 100}% of the total at each epoch boundary, and a newcomer enters
              at {b.rule.entryLimitBps / 100}%. Passing one third takes at least {b.rule.haltBoundaries} boundaries and passing
              two thirds at least {b.rule.controlBoundaries}, hashing the whole time, though not at the full rate from the
              start: its share of the window's work only has to keep {b.rule.entryLimitBps / 100} points ahead of its power. An epoch is{" "}
              {int(b.rule.epochLengthBlocks)} blocks, about {duration(b.hashRate.epochSeconds)} at the measured{" "}
              {b.hashRate.blockSeconds.toFixed(1)} s a block, so that is about{" "}
              {duration(b.rule.controlBoundaries * b.hashRate.epochSeconds)} at the least; the central estimate allows{" "}
              {b.central.epochs} epochs ({duration(b.central.hours * 3600)}).
            </p>
            <p className="prose">
              The newcomer also has to run a validator that signs: one that signs under {b.rule.signingProofBps / 100}% of an
              epoch's blocks gains no power at that boundary. That costs one server, not counted here. And everyone watching
              sees the new validator and its share rise for the {duration(b.rule.controlBoundaries * b.hashRate.epochSeconds)}{" "}
              it takes.
            </p>
          </div>

          <div className="card card-pad about-card">
            <h2 className="mine-h2">Inputs</h2>
            <p className="prose">
              The hash rates come from the chain (block {int(b.height)}, epoch {int(b.epoch)}). How fast a CPU hashes and what
              one costs can't: those are in <Ext href={DATA_FILE}>a data file</Ext>, last updated {b.dataUpdated}.
            </p>
            <div className="budget-table-wrap">
              <table className="budget-table">
                <thead>
                  <tr>
                    <th>CPU measured</th>
                    <th className="num">H/s per thread</th>
                    <th>Measured</th>
                    <th>Used for</th>
                  </tr>
                </thead>
                <tbody>
                  {b.hashRates.map((h) => (
                    <tr key={h.id} title={h.source}>
                      <td>{h.label}</td>
                      <td className="num mono">{int(h.hashesPerSecondPerThread)}</td>
                      <td className="mono">{h.measured}</td>
                      <td>{h.use === "typical" ? "Central estimate" : h.use === "best" ? "Cheaper case" : "—"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <div className="budget-table-wrap">
              <table className="budget-table">
                <thead>
                  <tr>
                    <th>Provider</th>
                    <th>Instance</th>
                    <th className="num">On-demand / vCPU-h</th>
                    <th className="num">Spot / vCPU-h</th>
                    <th>Checked</th>
                  </tr>
                </thead>
                <tbody>
                  {b.prices.map((p) => (
                    <tr key={`${p.provider} ${p.instance} ${p.region}`} title={`${p.source}; price list of ${p.priceListDate}`}>
                      <td>{p.provider}</td>
                      <td className="mono">
                        {p.instance} <span className="faint">{p.region}</span>
                      </td>
                      <td className="num mono">
                        {perVcpuHour(p.onDemandUsdPerVcpuHour)}
                        {p.provider === b.central.provider && p.instance === b.central.instance && <span className="faint"> central</span>}
                      </td>
                      <td className="num mono">
                        {perVcpuHour(p.spotUsdPerVcpuHour)}
                        {p.provider === b.low.provider && p.instance === b.low.instance && <span className="faint"> cheaper</span>}
                      </td>
                      <td className="mono">
                        {p.checked}
                        {p.placeholder && <span className="budget-flag">placeholder</span>}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>

          <div className="card card-pad about-card" id="budget-caveats">
            <h2 className="mine-h2">What this leaves out</h2>
            <ul className="budget-caveats">
              {b.caveats.map((c) => (
                <li key={c}>{c}</li>
              ))}
            </ul>
            <p className="prose faint">
              The same numbers as JSON: <a href="/api/security-budget">/api/security-budget</a>. Worked out once per epoch;
              this one at {b.generatedAt.replace("T", " ").replace("Z", " UTC")}.
            </p>
          </div>
        </>
      )}
    </div>
  );
}
