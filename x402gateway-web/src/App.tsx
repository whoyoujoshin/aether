import { NavLink, Route, Routes } from "react-router-dom";
import Directory from "./pages/Directory";
import Console from "./pages/Console";
import EndpointPage from "./pages/Endpoint";

export default function App() {
  return (
    <div className="layout">
      <header className="topbar">
        <NavLink to="/" className="brand">
          <img src="/aether-mark-reversed.svg" alt="" />
          <span className="brand-word">AETHER</span>
          <span className="brand-sub">x402 Gateway</span>
        </NavLink>
        <nav className="nav">
          <NavLink to="/" end>
            Directory
          </NavLink>
          <NavLink to="/console">Console</NavLink>
          <a href="/openapi.json">OpenAPI</a>
          <a href="/mcp/catalog.json">MCP catalog</a>
          <a href="/discovery/resources">Discovery</a>
        </nav>
      </header>
      <Routes>
        <Route path="/" element={<Directory />} />
        <Route path="/console" element={<Console />} />
        <Route path="/console/:slug" element={<EndpointPage />} />
      </Routes>
    </div>
  );
}
