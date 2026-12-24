const WHITEPAPER = "https://github.com/whoyoujoshin/aether/blob/main/docs/WHITEPAPER.md";
const GITHUB = "https://github.com/whoyoujoshin/aether";
const DOCS = "https://github.com/whoyoujoshin/aether/tree/main/docs";
const SITE = "https://aethchain.org";
const EXPLORER = "https://explorer.aethchain.org";
const POOL = "https://pool.aethchain.org";
const X = "https://x.com/BuildAether";
const DISCORD = "https://discord.gg/fQmTTcevfq";
const EMAIL = "support@aethchain.org";

function Ext({ href, children }: { href: string; children: string }) {
  return (
    <a href={href} target="_blank" rel="noopener noreferrer">
      {children}
    </a>
  );
}

export default function About() {
  return (
    <div className="page">
      <div className="page-head">
        <div>
          <h1 className="page-title">About</h1>
          <div className="page-sub">Aether (aethchain.org), aether-1</div>
        </div>
      </div>

      <div className="card card-pad about-card">
        <h2 className="mine-h2">What Aether is</h2>
        <p className="prose">
          Aether is a sovereign, staking-free proof-of-work blockchain built on Cosmos SDK and CometBFT. Validators are
          selected by real, tracked native mining work — not bonded capital — and account transactions require ML-DSA-44
          (Dilithium2 / FIPS 204) signatures from genesis.
        </p>
        <p className="prose">
          Warning: no independent security audit. This is early-stage software. Do not use it with funds you cannot afford
          to lose.
        </p>
      </div>

      <div className="card card-pad about-card">
        <h2 className="mine-h2">White paper</h2>
        <p className="prose">
          The technical design is in the white paper: work-weighted validator seats, post-quantum accounts, monetary
          policy, governance, launch, and open problems.
        </p>
        <p className="prose">
          <Ext href={WHITEPAPER}>Read the white paper (version 2)</Ext>
        </p>
      </div>

      <div className="card card-pad about-card">
        <h2 className="mine-h2">Contact</h2>
        <p className="prose">
          Email <a href={`mailto:${EMAIL}`}>{EMAIL}</a>.
        </p>
      </div>

      <div className="card card-pad about-card">
        <h2 className="mine-h2">Social and project pages</h2>
        <ul className="prose md-list about-links">
          <li>
            Website: <Ext href={SITE}>aethchain.org</Ext>
          </li>
          <li>
            Explorer: <Ext href={EXPLORER}>explorer.aethchain.org</Ext>
          </li>
          <li>
            Pool: <Ext href={POOL}>pool.aethchain.org</Ext>
          </li>
          <li>
            GitHub: <Ext href={GITHUB}>github.com/whoyoujoshin/aether</Ext>
          </li>
          <li>
            Docs: <Ext href={DOCS}>github.com/whoyoujoshin/aether/tree/main/docs</Ext>
          </li>
          <li>
            X: <Ext href={X}>@BuildAether</Ext>
          </li>
          <li>
            Discord: <Ext href={DISCORD}>Aether community</Ext>
          </li>
        </ul>
      </div>
    </div>
  );
}
