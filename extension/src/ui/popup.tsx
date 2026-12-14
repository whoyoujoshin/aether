import "./style.css";
import { useCallback, useEffect, useMemo, useState } from "react";
import { createRoot } from "react-dom/client";
import type { Activity, WalletState } from "../messages";
import { aeth, call, Copy, ErrorLine, Row, short } from "./common";

type Screen = "home" | "send" | "receive" | "activity" | "settings";

function useAsync() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const run = useCallback(async <T,>(fn: () => Promise<T>): Promise<T | undefined> => {
    setBusy(true);
    setError(undefined);
    try {
      return await fn();
    } catch (e) {
      setError((e as Error).message);
      return undefined;
    } finally {
      setBusy(false);
    }
  }, []);
  return { busy, error, setError, run };
}

// --- setting up ---

function Welcome({ onDone }: { onDone: (s: WalletState) => void }) {
  const [mode, setMode] = useState<"choose" | "create" | "recover">("choose");
  if (mode === "create") return <Create onDone={onDone} back={() => setMode("choose")} />;
  if (mode === "recover") return <Recover onDone={onDone} back={() => setMode("choose")} />;
  return (
    <div className="wrap">
      <h1>Aether Pay</h1>
      <p>Your Aether accounts in the browser. Websites can ask it to pay; nothing is paid without your approval.</p>
      <div className="card">
        <button className="primary" style={{ width: "100%" }} onClick={() => setMode("create")}>
          Create a new account
        </button>
        <p className="small muted">A new account and its 24-word recovery phrase.</p>
      </div>
      <div className="card">
        <button style={{ width: "100%" }} onClick={() => setMode("recover")}>
          I have a recovery phrase
        </button>
        <p className="small muted">The same 24 words open the same account here as in the Aether Pay desktop app.</p>
      </div>
    </div>
  );
}

function PasswordFields({ onSubmit, busy, label }: { onSubmit: (name: string, password: string) => void; busy: boolean; label: string }) {
  const [name, setName] = useState("Main");
  const [pw, setPw] = useState("");
  const [pw2, setPw2] = useState("");
  const problem = pw.length < 8 ? "At least 8 characters." : pw !== pw2 ? "The two don't match." : undefined;
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        if (!problem) onSubmit(name, pw);
      }}
    >
      <label>Account name</label>
      <input value={name} onChange={(e) => setName(e.target.value)} maxLength={40} />
      <label>Password for this browser</label>
      <input type="password" value={pw} onChange={(e) => setPw(e.target.value)} autoComplete="new-password" />
      <label>Same password again</label>
      <input type="password" value={pw2} onChange={(e) => setPw2(e.target.value)} autoComplete="new-password" />
      <p className="small muted">It encrypts your recovery phrase in this browser. It can't be recovered: your 24 words can.</p>
      {pw && problem && <div className="warn">{problem}</div>}
      <div className="btns">
        <button className="primary" disabled={busy || !!problem}>
          {busy ? "Working…" : label}
        </button>
      </div>
    </form>
  );
}

function Create({ onDone, back }: { onDone: (s: WalletState) => void; back: () => void }) {
  const [words, setWords] = useState<string[]>();
  const [step, setStep] = useState<"show" | "check" | "password">("show");
  const [saved, setSaved] = useState(false);
  const [answers, setAnswers] = useState<[string, string]>(["", ""]);
  const { busy, error, run } = useAsync();
  useEffect(() => {
    void run(async () => setWords((await call<{ mnemonic: string }>({ op: "generate" })).mnemonic.split(" ")));
  }, [run]);
  const ask = useMemo(() => {
    const a = Math.floor(Math.random() * 12);
    return [a, 12 + Math.floor(Math.random() * 12)] as [number, number];
  }, []);
  if (!words) return <div className="wrap">{error ? <ErrorLine error={error} /> : "…"}</div>;
  if (step === "show")
    return (
      <div className="wrap">
        <h1>Your recovery phrase</h1>
        <p>Write these 24 words down, in order, on paper. Anyone with them can spend from this account; without them, a lost password means a lost account.</p>
        <div className="words">
          {words.map((w, i) => (
            <span key={i}>
              <i>{i + 1}</i>
              {w}
            </span>
          ))}
        </div>
        <label style={{ display: "flex", gap: 8, alignItems: "center", color: "var(--text-2)" }}>
          <input type="checkbox" style={{ width: "auto" }} checked={saved} onChange={(e) => setSaved(e.target.checked)} />
          I've written them down, in order.
        </label>
        <div className="btns">
          <button onClick={back}>Back</button>
          <button className="primary" disabled={!saved} onClick={() => setStep("check")}>
            Next
          </button>
        </div>
      </div>
    );
  if (step === "check") {
    const right = answers[0].trim().toLowerCase() === words[ask[0]] && answers[1].trim().toLowerCase() === words[ask[1]];
    return (
      <div className="wrap">
        <h1>Check your words</h1>
        <label>Word {ask[0] + 1}</label>
        <input value={answers[0]} onChange={(e) => setAnswers([e.target.value, answers[1]])} autoFocus />
        <label>Word {ask[1] + 1}</label>
        <input value={answers[1]} onChange={(e) => setAnswers([answers[0], e.target.value])} />
        <div className="btns">
          <button onClick={() => setStep("show")}>Show them again</button>
          <button className="primary" disabled={!right} onClick={() => setStep("password")}>
            Next
          </button>
        </div>
      </div>
    );
  }
  return (
    <div className="wrap">
      <h1>Set a password</h1>
      <PasswordFields
        busy={busy}
        label="Create the account"
        onSubmit={(name, password) => void run(async () => onDone(await call<WalletState>({ op: "init", password, mnemonic: words.join(" "), name })))}
      />
      <ErrorLine error={error} />
    </div>
  );
}

function Recover({ onDone, back }: { onDone: (s: WalletState) => void; back: () => void }) {
  const [phrase, setPhrase] = useState("");
  const { busy, error, run } = useAsync();
  const n = phrase.trim() ? phrase.trim().split(/\s+/).length : 0;
  return (
    <div className="wrap">
      <h1>Recover an account</h1>
      <label>Recovery phrase (24 words)</label>
      <textarea value={phrase} onChange={(e) => setPhrase(e.target.value)} spellCheck={false} autoComplete="off" />
      <div className="small muted">{n} words</div>
      {n === 24 ? (
        <PasswordFields
          busy={busy}
          label="Recover"
          onSubmit={(name, password) => void run(async () => onDone(await call<WalletState>({ op: "init", password, mnemonic: phrase, name })))}
        />
      ) : (
        <div className="btns">
          <button onClick={back}>Back</button>
        </div>
      )}
      <ErrorLine error={error} />
    </div>
  );
}

function Unlock({ onDone }: { onDone: (s: WalletState) => void }) {
  const [pw, setPw] = useState("");
  const { busy, error, run } = useAsync();
  return (
    <div className="wrap">
      <h1>Aether Pay is locked</h1>
      <form onSubmit={(e) => (e.preventDefault(), void run(async () => onDone(await call<WalletState>({ op: "unlock", password: pw }))))}>
        <label>Password</label>
        <input type="password" value={pw} onChange={(e) => setPw(e.target.value)} autoFocus autoComplete="current-password" />
        <div className="btns">
          <button className="primary" disabled={busy || !pw}>
            {busy ? "Unlocking…" : "Unlock"}
          </button>
        </div>
      </form>
      <ErrorLine error={error} />
      <p className="small muted" style={{ marginTop: 16 }}>
        Forgot it? Remove the extension, add it again and recover with your 24 words.
      </p>
    </div>
  );
}

// --- the wallet ---

function Home({ s, go }: { s: WalletState; go: (x: Screen) => void }) {
  const [bal, setBal] = useState<string>();
  const { error, run } = useAsync();
  useEffect(() => {
    setBal(undefined);
    void run(async () => setBal(await call<string>({ op: "balance", address: s.selected })));
  }, [s.selected, run]);
  return (
    <div className="wrap">
      <div className="card">
        <div className="muted small">Balance</div>
        <div className="balance">{bal === undefined ? (error ? "—" : "…") : aeth(bal)}</div>
        <div className="mono small muted">
          {short(s.selected)} <Copy text={s.selected} />
        </div>
        <ErrorLine error={error && `Can't read the balance: ${error}`} />
        <div className="btns">
          <button className="primary" onClick={() => go("send")}>
            Send
          </button>
          <button onClick={() => go("receive")}>Receive</button>
        </div>
      </div>
      <ActivityList s={s} limit={5} />
    </div>
  );
}

function Send({ s, done }: { s: WalletState; done: () => void }) {
  const [to, setTo] = useState("");
  const [amount, setAmount] = useState("");
  const [memo, setMemo] = useState("");
  const [sent, setSent] = useState<{ txHash: string; status: string }>();
  const { busy, error, run } = useAsync();
  if (sent)
    return (
      <div className="wrap">
        <h1 className={sent.status === "confirmed" ? "ok" : undefined}>{sent.status === "confirmed" ? "Sent" : "Sent, waiting for a block"}</h1>
        <Row label="Transaction" mono>
          {sent.txHash} <Copy text={sent.txHash} />
        </Row>
        {s.explorer && (
          <p>
            <a href={`${s.explorer}/tx/${sent.txHash}`} target="_blank" rel="noreferrer" style={{ color: "var(--red)" }}>
              See it on the explorer
            </a>
          </p>
        )}
        <div className="btns">
          <button onClick={done}>Done</button>
        </div>
      </div>
    );
  return (
    <div className="wrap">
      <h1>Send AETH</h1>
      <form onSubmit={(e) => (e.preventDefault(), void run(async () => setSent(await call<{ txHash: string; status: string }>({ op: "send", to, amount: /aeth$/i.test(amount.trim()) ? amount : `${amount} AETH`, memo }))))}>
        <label>To</label>
        <input value={to} onChange={(e) => setTo(e.target.value.trim())} placeholder="aether1…" spellCheck={false} />
        <label>Amount (AETH)</label>
        <input value={amount} onChange={(e) => setAmount(e.target.value)} placeholder="0.5" inputMode="decimal" />
        <label>Memo (optional, public)</label>
        <input value={memo} onChange={(e) => setMemo(e.target.value)} maxLength={256} />
        <p className="small muted">A fee of about 0.00004 AETH is added. Payments can't be undone.</p>
        <div className="btns">
          <button type="button" onClick={done}>
            Cancel
          </button>
          <button className="primary" disabled={busy || !to || !amount}>
            {busy ? "Sending…" : "Send"}
          </button>
        </div>
      </form>
      <ErrorLine error={error} />
    </div>
  );
}

function Receive({ s, done }: { s: WalletState; done: () => void }) {
  return (
    <div className="wrap">
      <h1>Receive AETH</h1>
      <p>Send only AETH on {s.chainId} to this address:</p>
      <div className="card mono">{s.selected}</div>
      <div className="btns">
        <button onClick={done}>Done</button>
        <button className="primary" onClick={() => void navigator.clipboard.writeText(s.selected)}>
          Copy address
        </button>
      </div>
    </div>
  );
}

function ActivityList({ s, limit }: { s: WalletState; limit?: number }) {
  const [items, setItems] = useState<Activity[]>();
  useEffect(() => {
    void call<Activity[]>({ op: "activity" }).then(setItems, () => setItems([]));
  }, [s.selected]);
  const mine = (items ?? []).slice(0, limit ?? 100);
  return (
    <div className="card">
      <div className="muted small">Sent from this browser</div>
      {mine.length === 0 && <p className="small muted">Nothing yet.</p>}
      {mine.map((a) => (
        <div key={a.hash} className="item">
          <span>
            {a.kind === "x402" ? "Paid " : "Sent "}
            <b>{aeth(a.uaeth)}</b>
            <span className="muted"> to {short(a.to)}</span>
            {a.origin && <div className="muted">for {a.origin}</div>}
          </span>
          <span className="muted" style={{ textAlign: "right" }}>
            {a.status}
            <br />
            {s.explorer ? (
              <a href={`${s.explorer}/tx/${a.hash}`} target="_blank" rel="noreferrer" style={{ color: "var(--red)" }}>
                {a.hash.slice(0, 8)}
              </a>
            ) : (
              a.hash.slice(0, 8)
            )}
          </span>
        </div>
      ))}
      {s.explorer && (
        <p className="small">
          <a href={`${s.explorer}/address/${s.selected}`} target="_blank" rel="noreferrer" style={{ color: "var(--red)" }}>
            Full history on the explorer
          </a>
        </p>
      )}
    </div>
  );
}

function Settings({ s, update }: { s: WalletState; update: (s: WalletState) => void }) {
  const [rpc, setRpc] = useState(s.rpc);
  const [phrase, setPhrase] = useState("");
  const [name, setName] = useState("");
  const [pw, setPw] = useState("");
  const [shown, setShown] = useState<string>();
  const [made, setMade] = useState<string>();
  const { busy, error, run } = useAsync();
  return (
    <div className="wrap">
      <h2>Network</h2>
      <label>Node (RPC)</label>
      <input value={rpc} onChange={(e) => setRpc(e.target.value)} spellCheck={false} />
      <div className="small muted">On {s.chainId}. A node of your own works too; it must be https.</div>
      <div className="btns">
        <button
          disabled={busy || rpc.trim() === s.rpc}
          onClick={() =>
            void run(async () => {
              const origin = new URL(rpc.trim()).origin;
              // Reaching a node needs the browser's permission: Aether's public one has it from the
              // manifest; any other is asked here, while the click still counts as the person's gesture.
              if (!(await chrome.permissions.contains({ origins: [origin + "/*"] }))) {
                if (!(await chrome.permissions.request({ origins: [origin + "/*"] }))) throw new Error("the browser's permission to reach that node was refused");
              }
              update(await call<WalletState>({ op: "settings", rpc }));
            })
          }
        >
          Use this node
        </button>
      </div>

      <h2>Lock</h2>
      <label>Lock after</label>
      <select value={s.autoLockMinutes} onChange={(e) => void run(async () => update(await call<WalletState>({ op: "settings", autoLockMinutes: Number(e.target.value) })))}>
        <option value={5}>5 minutes</option>
        <option value={15}>15 minutes</option>
        <option value={60}>60 minutes</option>
        <option value={0}>never (until the browser closes)</option>
      </select>

      <h2>Connected sites</h2>
      {Object.keys(s.sites).length === 0 && <p className="small muted">None.</p>}
      {Object.entries(s.sites).map(([origin, site]) => (
        <div key={origin} className="item">
          <span className="mono">
            {origin}
            <div className="muted">{short(site.account)}</div>
          </span>
          <button className="link" onClick={() => void run(async () => update(await call<WalletState>({ op: "disconnect", origin })))}>
            Disconnect
          </button>
        </div>
      ))}

      <h2>Accounts</h2>
      <label>Name</label>
      <input value={name} onChange={(e) => setName(e.target.value)} maxLength={40} placeholder="Savings" />
      <label>Recovery phrase (leave empty for a new account)</label>
      <textarea value={phrase} onChange={(e) => setPhrase(e.target.value)} spellCheck={false} autoComplete="off" />
      <div className="btns">
        <button
          disabled={busy}
          onClick={() =>
            void run(async () => {
              const r = await call<{ address: string; mnemonic?: string }>({ op: "addAccount", mnemonic: phrase, name: name || "Account" });
              setMade(r.mnemonic);
              setPhrase("");
              update(await call<WalletState>({ op: "state" }));
            })
          }
        >
          Add account
        </button>
      </div>
      {made && (
        <div className="card">
          <p className="warn">New account's recovery phrase: write it down now.</p>
          <div className="mono small">{made}</div>
        </div>
      )}

      <h2>Recovery phrase</h2>
      <label>Password, to show {short(s.selected)}'s 24 words</label>
      <input type="password" value={pw} onChange={(e) => setPw(e.target.value)} autoComplete="current-password" />
      <div className="btns">
        <button disabled={busy || !pw} onClick={() => void run(async () => setShown((await call<{ mnemonic: string }>({ op: "reveal", password: pw, address: s.selected })).mnemonic))}>
          Show
        </button>
      </div>
      {shown && <div className="card mono small">{shown}</div>}
      <ErrorLine error={error} />
    </div>
  );
}

function App() {
  const [s, setS] = useState<WalletState>();
  const [screen, setScreen] = useState<Screen>("home");
  const [error, setError] = useState<string>();
  useEffect(() => {
    call<WalletState>({ op: "state" }).then(setS, (e) => setError((e as Error).message));
  }, []);
  if (error) return <div className="wrap error">{error}</div>;
  if (!s) return <div className="wrap muted">…</div>;
  if (!s.initialized) return <Welcome onDone={setS} />;
  if (!s.unlocked) return <Unlock onDone={setS} />;
  return (
    <>
      <div className="top">
        <span className="brand">AETHER PAY</span>
        <span className="chain">{s.chainId}</span>
        <span className="grow" />
        <select
          style={{ width: 110, padding: "4px 6px" }}
          value={s.selected}
          onChange={(e) => void call<WalletState>({ op: "select", address: e.target.value }).then(setS)}
          title="Account"
        >
          {s.accounts.map((a) => (
            <option key={a.address} value={a.address}>
              {a.name}
            </option>
          ))}
        </select>
        <button className="link" onClick={() => void call<WalletState>({ op: "lock" }).then(setS)} title="Lock">
          Lock
        </button>
      </div>
      <div className="tabs">
        {(["home", "activity", "settings"] as Screen[]).map((x) => (
          <button key={x} className={screen === x ? "on" : undefined} onClick={() => setScreen(x)}>
            {x === "home" ? "Wallet" : x === "activity" ? "Activity" : "Settings"}
          </button>
        ))}
      </div>
      {screen === "home" && <Home s={s} go={setScreen} />}
      {screen === "send" && <Send s={s} done={() => setScreen("home")} />}
      {screen === "receive" && <Receive s={s} done={() => setScreen("home")} />}
      {screen === "activity" && (
        <div className="wrap">
          <ActivityList s={s} />
        </div>
      )}
      {screen === "settings" && <Settings s={s} update={setS} />}
    </>
  );
}

createRoot(document.getElementById("root")!).render(<App />);
