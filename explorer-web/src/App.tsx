import { useEffect, useState } from "react";
import { Routes, Route, Link, useLocation } from "react-router-dom";
import { HaltBanner, LivenessProvider } from "./components/HaltBanner";
import { api } from "./api";
import { setAssets } from "./format";
import { TopBar } from "./components/TopBar";
import { POOL_URL } from "./components/MergedMiningCard";
import { useNetwork } from "./network";
import Validators from "./pages/Validators";
import Governance from "./pages/Governance";
import Address from "./pages/Address";
import Transaction from "./pages/Transaction";
import Block from "./pages/Block";
import Services from "./pages/Services";
import Jobs from "./pages/Jobs";
import JobPage from "./pages/Job";
import JobStart from "./pages/JobStart";
import Arena from "./pages/Arena";
import ArenaMatch from "./pages/ArenaMatch";
import ArenaNew from "./pages/ArenaNew";
import ArenaAgent from "./pages/ArenaAgent";
import Agents from "./pages/Agents";
import AgentProfilePage, { AgentFind } from "./pages/AgentProfile";
import Faucet from "./pages/Faucet";
import Mine from "./pages/Mine";
import About from "./pages/About";
import Security from "./pages/Security";
import Quest from "./pages/Quest";
import IBC from "./pages/IBC";
import Accounts from "./pages/Accounts";
import HelixOverview from "./pages/HelixOverview";
import HelixBlocks from "./pages/HelixBlocks";
import { ChainProvider, useChain } from "./chain";

function NotFound() {
  return (
    <div className="page">
      <h1 className="page-title">Page not found</h1>
      <div className="page-sub">
        Nothing lives at this address. <Link to="/">Back to the overview</Link>
      </div>
    </div>
  );
}

/** The overview fetches on its own. Waiting for the chain probe first
 * held Recent transactions back behind the counterparty RPC. */
function Overview() {
  return <HelixOverview />;
}

function BlocksPage() {
  const { ready } = useChain();
  if (!ready) return null;
  return <HelixBlocks />;
}

export default function App() {
  return (
    <ChainProvider>
      <LivenessProvider>
        <Shell />
      </LivenessProvider>
    </ChainProvider>
  );
}

function Shell() {
  // The overview draws its own top bar inside its hero glow.
  const home = useLocation().pathname === "/";
  const net = useNetwork();
  // Which denoms have names (USDC over the explorer's one channel); redraw once known.
  const [, setAssetsLoaded] = useState(false);
  useEffect(() => {
    api.assets().then((r) => { setAssets(r.assets); setAssetsLoaded(true); }).catch(() => {});
  }, []);

  return (
    <div className="layout">
      {!home && <TopBar />}
      <HaltBanner />
      <Routes>
        <Route path="/" element={<Overview />} />
        <Route path="/blocks" element={<BlocksPage />} />
        <Route path="/blocks/:height" element={<Block />} />
        <Route path="/validators" element={<Validators />} />
        <Route path="/governance" element={<Governance />} />
        <Route path="/services" element={<Services />} />
        <Route path="/job-board" element={<Jobs />} />
        <Route path="/job-board/start" element={<JobStart />} />
        <Route path="/job-board/:id" element={<JobPage />} />
        <Route path="/arena" element={<Arena />} />
        <Route path="/arena/new" element={<ArenaNew />} />
        <Route path="/arena/agent/:address" element={<ArenaAgent />} />
        <Route path="/arena/:id" element={<ArenaMatch />} />
        <Route path="/ibc" element={<IBC />} />
        <Route path="/accounts" element={<Accounts />} />
        <Route path="/accounts/:address" element={<Accounts />} />
        <Route path="/agents" element={<Agents />} />
        <Route path="/agent" element={<AgentFind />} />
        <Route path="/agent/:address" element={<AgentProfilePage />} />
        <Route path="/faucet" element={<Faucet />} />
        <Route path="/mine" element={<Mine />} />
        <Route path="/security" element={<Security />} />
        <Route path="/about" element={<About />} />
        <Route path="/quest" element={<Quest />} />
        <Route path="/address/:address" element={<Address />} />
        <Route path="/tx/:hash" element={<Transaction />} />
        <Route path="*" element={<NotFound />} />
      </Routes>
      <div className="footer">
        <img src="/aether-mark-reversed.svg" alt="" />
        Aether Explorer · read live from the chain
        <nav className="footer-links" aria-label="Community">
          <a href="https://discord.gg/fQmTTcevfq" target="_blank" rel="noopener noreferrer">
            Discord
          </a>
          <a href="https://x.com/BuildAether" target="_blank" rel="noopener noreferrer">
            X
          </a>
          <a href="https://github.com/whoyoujoshin/aether" target="_blank" rel="noopener noreferrer">
            GitHub
          </a>
          {(!net.loaded || net.mainnet) && (
            <a href={POOL_URL} target="_blank" rel="noopener noreferrer">
              Pool
            </a>
          )}
          <a
            href="https://glama.ai/mcp/connectors/io.github.whoyoujoshin/aether-wallet"
            target="_blank"
            rel="noopener noreferrer"
          >
            Listed on Glama
          </a>
          {(!net.loaded || net.mainnet) && (
            <a
              href="https://x402-list.com/services/aether-aethchain-org-aether-1-paid-services"
              target="_blank"
              rel="noopener noreferrer"
            >
              Listed on x402 List
            </a>
          )}
          {(!net.loaded || net.mainnet) && (
            <a href="https://mcp.tc/i/whoyoujoshin-aether" target="_blank" rel="noopener noreferrer">
              Listed on mcp.tc
            </a>
          )}
          <a href="https://db-ip.com" target="_blank" rel="noopener noreferrer">
            IP geolocation by DB-IP
          </a>
        </nav>
      </div>
    </div>
  );
}
