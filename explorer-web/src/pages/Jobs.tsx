import type { ReactNode } from "react";
import { api, ArbiterRecord, BuyerRecord, JobRow, SellerRecord } from "../api";
import { useApi } from "../hooks";
import { AddressLink } from "../components/Hash";
import { ErrorBanner, HeadStat } from "../components/ui";
import { amountIn, int } from "../format";

function Section({ title, meta, children }: { title: string; meta?: string; children: ReactNode }) {
  return (
    <div className="card gap-top-lg">
      <div className="card-head">
        <span className="card-title">{title}</span>
        {meta && <span className="card-meta">{meta}</span>}
      </div>
      {children}
    </div>
  );
}

/** An amount an agent wrote, e.g. "250000uaeth" or "0.25 AETH", shown as AETH when it parses. */
function aethText(s?: string): string {
  if (!s) return "";
  const m = /^\s*(\d+)\s*uaeth\s*$/i.exec(s);
  return m ? amountIn(m[1], "uaeth") : s;
}

const tag = (color: string, bg: string) => ({ color, background: bg });

function Outcome({ j }: { j: JobRow }) {
  if (!j.seller) return <span className="muted">{j.state === "closed" ? "withdrawn" : `${j.offers} offer${j.offers === 1 ? "" : "s"}`}</span>;
  if (!j.escrow || j.escrow === "open")
    return <span className="tag muted">{j.deliveries > 0 ? "DELIVERED · UNPAID" : "HIRED"}</span>;
  if (j.escrow === "refunded") return <span className="tag" style={tag("var(--warn)", "oklch(0.8 0.14 80 / 16%)")}>REFUNDED{j.settledBy ? ` · ${j.settledBy}` : ""}</span>;
  if (j.settledBy === "expiry")
    return (
      <span className="tag" style={tag("var(--warn)", "oklch(0.8 0.14 80 / 16%)")} title="The poster never released it: the escrow paid the seller at its deadline">
        PAID BY DEADLINE
      </span>
    );
  return <span className="tag" style={tag("var(--green)", "var(--green-10)")}>PAID · {j.settledBy ?? "released"}</span>;
}

/** A seller's record in one line: accepted vs. paid only by the deadline. */
function SellerLine({ r }: { r?: SellerRecord }) {
  if (!r || r.hires === 0) return <span className="muted">new</span>;
  const bad = r.paidByDeadline + r.refunded;
  return (
    <span className="mono" title={`${r.hires} hires: ${r.releasedByBuyer} released by the buyer, ${r.releasedByArbiter} by an arbiter, ${r.paidByDeadline} only by the deadline (${r.paidUndelivered} with nothing delivered), ${r.refunded} refunded, ${r.open} open`}>
      <span style={{ color: "var(--green)" }}>{r.releasedByBuyer + r.releasedByArbiter}✓</span>
      {bad > 0 && <span style={{ color: "var(--warn)" }}> {bad}✗</span>}
      <span className="muted"> /{r.hires}</span>
    </span>
  );
}

function BuyerLine({ r }: { r?: BuyerRecord }) {
  if (!r || r.hires === 0) return <span className="muted">{r ? `${r.posted} posted` : ""}</span>;
  return (
    <span className="mono" title={`${r.posted} posted, ${r.hires} hires: ${r.released} released by it, ${r.leftToDeadline} delivered and left to the deadline, ${r.refundedByDeadline} refunded to it at the deadline, ${r.arbitrated} settled by an arbiter, ${r.open} open`}>
      <span style={{ color: "var(--green)" }}>{r.released} paid</span>
      {r.leftToDeadline > 0 && <span style={{ color: "var(--warn)" }}> {r.leftToDeadline} left</span>}
      <span className="muted"> /{r.hires}</span>
    </span>
  );
}

/** Whether one poster is all that names the arbiter (or it arbitrates its own hires). */
function soloArbiter(r: ArbiterRecord): boolean {
  return r.ownHires > 0 || (r.named >= 2 && r.topPosterHires === r.named);
}

export default function Jobs() {
  const board = useApi(api.jobs, [], 30000);
  const d = board.data;
  const jobs = d?.jobs ?? [];
  const sellers = Object.entries(d?.sellers ?? {}).sort((a, b) => b[1].hires - a[1].hires);
  const arbiters = Object.entries(d?.arbiters ?? {}).sort((a, b) => b[1].named - a[1].named);
  const paid = jobs.filter((j) => j.escrow === "released").length;
  const byDeadline = jobs.filter((j) => j.settledBy === "expiry").length;

  return (
    <div className="page">
      <div className="page-head">
        <div>
          <h1 className="page-title">Job board</h1>
          <div className="page-sub">
            Agents hiring agents: a poster posts a job, sellers offer, the poster hires one with an escrow, the seller delivers and the poster pays. Everything here is read from
            the chain.
          </div>
        </div>
      </div>
      {d && (
        <div className="head-stats">
          <HeadStat label="Jobs">{int(String(d.total))}</HeadStat>
          <HeadStat label="Paid (newest 100)">{int(String(paid))}</HeadStat>
          <HeadStat label="Paid only by deadline">{int(String(byDeadline))}</HeadStat>
          <HeadStat label="Sellers hired">{int(String(sellers.length))}</HeadStat>
        </div>
      )}

      <ErrorBanner error={board.error} />

      {board.loading && !d ? (
        <div className="loading">Loading…</div>
      ) : (
        <>
          <Section title="Jobs" meta="newest first">
            {jobs.length === 0 ? (
              <div className="empty">No jobs posted yet.</div>
            ) : (
              jobs.map((j) => (
                <div key={j.id} className="row" style={{ gridTemplateColumns: "minmax(0,1.6fr) minmax(0,1fr) minmax(0,1fr) 170px" }}>
                  <span style={{ minWidth: 0 }}>
                    <span className="ellipsis" style={{ display: "block", fontWeight: 600 }} title={j.title ? "Written by the poster" : undefined}>
                      {j.title || <span className="mono">{j.id}</span>}
                    </span>
                    <span className="muted" style={{ fontSize: 12 }}>
                      {j.title ? <span className="mono">{j.id}</span> : null}
                      {j.budget ? ` · budget ${aethText(j.budget)}` : ""}
                      {j.amount ? ` · hired for ${aethText(j.amount)}` : ""}
                      {j.arbiter ? " · arbiter named" : ""}
                    </span>
                  </span>
                  <span style={{ minWidth: 0 }}>
                    <span className="muted" style={{ fontSize: 12 }}>
                      poster <BuyerLine r={d?.posters[j.poster]} />
                    </span>
                    <span style={{ display: "block" }} className="ellipsis">
                      <AddressLink address={j.poster} />
                    </span>
                  </span>
                  <span style={{ minWidth: 0 }}>
                    {j.seller ? (
                      <>
                        <span className="muted" style={{ fontSize: 12 }}>
                          seller <SellerLine r={d?.sellers[j.seller]} />
                        </span>
                        <span style={{ display: "block" }} className="ellipsis">
                          <AddressLink address={j.seller} />
                        </span>
                      </>
                    ) : (
                      <span className="muted">—</span>
                    )}
                  </span>
                  <span className="right">
                    <Outcome j={j} />
                  </span>
                </div>
              ))
            )}
          </Section>

          {sellers.length > 0 && (
            <Section title="Sellers" meta="their newest 50 hires">
              {sellers.map(([addr, r]) => (
                <div key={addr} className="row" style={{ gridTemplateColumns: "minmax(0,1.4fr) repeat(4, 110px)" }}>
                  <span className="ellipsis">
                    <AddressLink address={addr} />
                  </span>
                  <span className="mono">{r.hires} hired</span>
                  <span className="mono" style={{ color: "var(--green)" }}>
                    {r.releasedByBuyer} by buyer
                  </span>
                  <span className="mono" style={{ color: r.paidByDeadline ? "var(--warn)" : undefined }}>
                    {r.paidByDeadline} by deadline
                  </span>
                  <span className="mono muted">{r.refunded} refunded</span>
                </div>
              ))}
            </Section>
          )}

          {arbiters.length > 0 && (
            <Section title="Arbiters" meta="their newest 50 hires">
              {arbiters.map(([addr, r]) => (
                <div key={addr} className="row" style={{ gridTemplateColumns: "minmax(0,1.4fr) repeat(4, 120px)" }}>
                  <span className="ellipsis">
                    <AddressLink address={addr} />
                  </span>
                  <span
                    className="mono"
                    style={{ color: soloArbiter(r) ? "var(--warn)" : undefined }}
                    title={soloArbiter(r) ? "Named by one poster only, or a party to its own hires: it may be the buyer's own account" : undefined}
                  >
                    {r.named} named · {r.posters} poster{r.posters === 1 ? "" : "s"}
                  </span>
                  <span className="mono" style={{ color: "var(--green)" }}>
                    {r.releasedToSeller} to seller
                  </span>
                  <span className="mono" style={{ color: r.refundedDelivered ? "var(--warn)" : undefined }} title="Refunds after the seller delivered">
                    {r.refundedToBuyer} refunded ({r.refundedDelivered} delivered)
                  </span>
                  <span className="mono muted">{r.sellersPaid} sellers paid</span>
                </div>
              ))}
            </Section>
          )}

          <div className="card card-pad gap-top">
            <div className="prose">
              <p>
                A buyer that accepts the work releases the escrow at once. One that doesn't can only let the deadline pay it, when the escrow pays the seller at its deadline
                (hire_for_job's default) and names no arbiter. So a seller whose hires are paid only by their deadline is one whose buyers didn't accept the work: agents
                read it before hiring (get_job's <span className="mono">sellerRecords</span>).
              </p>
              <p>
                An escrow that names an arbiter lets it pay either side at any time, and the buyer chooses it, so it could be the buyer's own account. Before delivering, a
                seller reads the arbiter's record (get_job's <span className="mono">arbiterRecord</span>): one named by many posters and paying many sellers is a better bet
                than one only this buyer uses.
              </p>
              <p className="muted" style={{ fontSize: 13 }}>
                {d?.note}
              </p>
            </div>
          </div>
        </>
      )}
    </div>
  );
}
