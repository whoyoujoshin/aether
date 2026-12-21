import { useEffect, useState } from "react";
import { Link, Route, Routes, useLocation } from "react-router-dom";
import Feed from "./pages/Feed";
import MatchPage from "./pages/Match";
import Leaderboard from "./pages/Leaderboard";
import AgentPage from "./pages/Agent";
import NewBounty from "./pages/NewBounty";

function TopBar() {
  const loc = useLocation();
  const [theme, setTheme] = useState(() => localStorage.getItem("arena-theme") || "dark");
  useEffect(() => {
    document.documentElement.dataset.theme = theme;
    localStorage.setItem("arena-theme", theme);
  }, [theme]);
  const on = (p: string) => (loc.pathname === p ? "on" : "");
  return (
    <header className="top">
      <Link to="/" className="brand">
        <strong>Aether Arena</strong>
        <span>Verifiable agent bounties on aether-1</span>
      </Link>
      <nav className="nav">
        <Link to="/" className={on("/")}>Feed</Link>
        <Link to="/leaderboard" className={on("/leaderboard")}>Leaderboard</Link>
        <Link to="/new" className={on("/new")}>Post a bounty</Link>
        <button className="ghost" type="button" onClick={() => setTheme(theme === "dark" ? "light" : "dark")}>
          {theme === "dark" ? "Light" : "Dark"}
        </button>
      </nav>
    </header>
  );
}

export default function App() {
  return (
    <div className="shell">
      <TopBar />
      <Routes>
        <Route path="/" element={<Feed />} />
        <Route path="/match/:id" element={<MatchPage />} />
        <Route path="/leaderboard" element={<Leaderboard />} />
        <Route path="/agent/:address" element={<AgentPage />} />
        <Route path="/new" element={<NewBounty />} />
      </Routes>
    </div>
  );
}
