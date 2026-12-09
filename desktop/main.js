// Electron shell for Aether Pay Desktop. Deliberately thin: all real
// wallet logic (keyring, signing, chain queries) lives in the
// cmd/walletapi Go binary, spawned here as a child process exactly the
// way a user running it by hand would. This window loads
// web/aether-pay-desktop.html and points it at that local process
// (http://localhost:8090). The shell adds only what a page can't do
// itself: open links in the browser, and update the app.
const { app, BrowserWindow, shell, ipcMain } = require("electron");
const { autoUpdater } = require("electron-updater");
const { spawn } = require("child_process");
const path = require("path");
const os = require("os");
const http = require("http");
const crypto = require("crypto");
const fs = require("fs");

const PORT = 8090;
const EXPLORER_URL = "https://explorer.aethchain.org"; // aether-1's public explorer
const RELEASES_URL = "https://github.com/whoyoujoshin/aether/releases";
const HEALTH_URL = `http://localhost:${PORT}/api/accounts`;
const UPDATE_CHECK_EVERY_MS = 6 * 60 * 60 * 1000;

// A fresh secret per launch, known only to walletapi and this window:
// walletapi signs with this machine's keys, and without it any web page
// open in a browser could ask it to spend (see cmd/walletapi withCORS).
// Passed through the environment, not the command line, which other
// local users can read.
const API_TOKEN = crypto.randomBytes(32).toString("hex");

let backendProcess = null;
let mainWindow = null;

// One copy at a time. walletapi listens on a fixed port, so a second
// copy's walletapi can't start, and its window would ask the first
// copy's walletapi with a token it doesn't know: every request refused,
// which looked like a wallet with no accounts. Opening the app again
// brings the open window to the front instead.
const firstInstance = app.requestSingleInstanceLock();
if (!firstInstance) {
  app.quit();
} else {
  app.on("second-instance", () => {
    if (!mainWindow) return;
    if (mainWindow.isMinimized()) mainWindow.restore();
    mainWindow.show();
    mainWindow.focus();
  });
}

function backendBinaryPath() {
  const osKey = { win32: "win", darwin: "mac", linux: "linux" }[process.platform];
  const archKey = { x64: "x64", arm64: "arm64" }[process.arch];
  const binName = process.platform === "win32" ? "walletapi.exe" : "walletapi";

  if (!osKey || !archKey) {
    throw new Error(`Unsupported platform/arch: ${process.platform}/${process.arch}`);
  }

  // Packaged app: electron-builder copies resources/<os>-<arch>/* into
  // "backend" under process.resourcesPath (see package.json's "build"
  // config). Dev mode: read straight from the resources/ dir this
  // repo's build-backend.js script populates.
  if (app.isPackaged) {
    return path.join(process.resourcesPath, "backend", binName);
  }
  return path.join(__dirname, "resources", `${osKey}-${archKey}`, binName);
}

// The wallet keeps its own keyring (Electron's userData, named after the package: %APPDATA%\aether-pay-desktop\keyring, ~/.config/aether-pay-desktop/keyring, ~/Library/Application Support/aether-pay-desktop/keyring),
// so it lists only accounts its user created or chose to bring over,
// never every key the CLI tools ever made in ~/.aether.
// The keys are encrypted (--keyring-backend file): walletapi asks the
// window for the password, holds it in memory only, and moves accounts an
// earlier version kept unencrypted into it (cmd/walletapi/keyring.go).
// The network (Settings → Network) lives in settings.json beside the
// keyring. It is always mainnet (aether-1): the public testnet was
// retired on 2026-12-05, so an old "testnet" setting means mainnet too.
// A node's gRPC and RPC, if given, replace aether-1's public node.
function settingsPath() {
  return path.join(app.getPath("userData"), "settings.json");
}
function readSettings() {
  try {
    return JSON.parse(fs.readFileSync(settingsPath(), "utf8"));
  } catch {
    return {};
  }
}
function validNetwork(s) {
  if (!s || s.network !== "mainnet") return "network must be mainnet (the public testnet was retired on 2026-12-05)";
  if (!s.grpc && !s.rpc) return ""; // aether-1's public node
  if (!/^[^\s/]+:\d+$/.test(s.grpc || "")) return "a node's gRPC must be host:port";
  if (!/^https?:\/\/\S+$/.test(s.rpc || "")) return "a node's RPC must be a URL";
  return "";
}

function backendArgs() {
  const s = readSettings();
  const args = [
    "--keyring-dir", path.join(app.getPath("userData"), "keyring"),
    "--keyring-backend", "file",
    "--legacy-keyring-dir", path.join(os.homedir(), ".aether"),
  ];
  args.push("--network", "mainnet");
  if (s.network === "mainnet" && s.grpc && s.rpc && !validNetwork(s)) {
    args.push("--grpc", s.grpc, "--rpc", s.rpc);
  }
  return args;
}

function startBackend() {
  const binPath = backendBinaryPath();
  backendProcess = spawn(binPath, backendArgs(), {
    stdio: ["ignore", "pipe", "pipe"],
    // The network (--network) brings its own USDC; an AETHER_USDC_* setting
    // already in the environment still wins.
    env: Object.assign({}, process.env, { AETHER_WALLET_TOKEN: API_TOKEN }),
  });

  backendProcess.stdout.on("data", (d) => process.stdout.write(`[walletapi] ${d}`));
  backendProcess.stderr.on("data", (d) => process.stderr.write(`[walletapi] ${d}`));
  backendProcess.on("error", (err) => {
    console.error("Failed to start walletapi backend:", err);
  });
  backendProcess.on("exit", (code) => {
    console.log(`walletapi backend exited with code ${code}`);
    backendProcess = null;
  });
}

function stopBackend() {
  if (backendProcess) {
    backendProcess.kill();
    backendProcess = null;
  }
}

// Stops walletapi and waits for it to exit, so its port is free again.
function stopBackendAndWait(timeoutMs = 5000) {
  const p = backendProcess;
  if (!p) return Promise.resolve();
  return new Promise((resolve) => {
    const done = () => resolve();
    p.once("exit", done);
    setTimeout(done, timeoutMs);
    stopBackend();
  });
}

function waitForBackend(timeoutMs = 10000, intervalMs = 200) {
  const deadline = Date.now() + timeoutMs;
  return new Promise((resolve) => {
    const attempt = () => {
      const retry = () => {
        if (Date.now() >= deadline) {
          resolve(false);
          return;
        }
        setTimeout(attempt, intervalMs);
      };
      // Only our own walletapi answers 200 with this launch's token;
      // anything else on the port (another program, an old walletapi)
      // refuses it, so keep waiting rather than open against it.
      const req = http.get(HEALTH_URL, { headers: { "X-Wallet-Token": API_TOKEN } }, (res) => {
        res.resume();
        if (res.statusCode === 200) resolve(true);
        else retry();
      });
      req.on("error", retry);
    };
    attempt();
  });
}

// --- Updates ---
//
// From this repo's GitHub releases (package.json build.publish), which
// carry the installer, its .blockmap and the update-info .yml: an
// update downloads only the blocks that changed when it can, not the
// whole installer again. Mainnet releases (v1.x) are full releases and
// the app takes only those; a -testnet build (retired 2026-12-05) still
// looked at prereleases. Nothing downloads or installs until the
// user asks. The Windows installer and the Linux AppImage update
// themselves (electron-updater replaces the AppImage file in place;
// APPIMAGE is set only when running from one). The .deb is updated by
// installing the new one, and the Mac app by downloading the new .dmg:
// macOS's updater (Squirrel.Mac) accepts only an app signed with an
// Apple Developer ID, and these builds are signed ad hoc.
const updatable = app.isPackaged && (process.platform === "win32" ||
  (process.platform === "linux" && !!process.env.APPIMAGE));
let updateState = { state: updatable ? "idle" : "unsupported" };

function setUpdateState(s) {
  updateState = s;
  if (mainWindow) mainWindow.webContents.send("update-state", s);
}

function setupUpdates() {
  ipcMain.handle("app-info", () => ({
    version: app.getVersion(),
    platform: process.platform,
    updatable,
    releasesUrl: RELEASES_URL,
  }));
  ipcMain.handle("update-state", () => updateState);
  ipcMain.handle("network-get", () => readSettings());
  // Keeps the choice and restarts walletapi on it; the window reloads and
  // asks for the password again (a restart forgets it).
  ipcMain.handle("network-set", async (_event, s) => {
    const next = { network: s && s.network, grpc: (s && s.grpc) || "", rpc: (s && s.rpc) || "" };
    const problem = validNetwork(next);
    if (problem) throw new Error(problem);
    fs.writeFileSync(settingsPath(), JSON.stringify(next, null, 2));
    await stopBackendAndWait();
    startBackend();
    await waitForBackend();
    if (mainWindow) mainWindow.reload();
  });
  ipcMain.handle("update-check", () => checkForUpdates());
  ipcMain.handle("update-download", async () => {
    if (!updatable || updateState.state !== "available") return updateState;
    try {
      await autoUpdater.downloadUpdate();
    } catch (err) {
      setUpdateState({ state: "error", message: err.message });
    }
    return updateState;
  });
  ipcMain.handle("update-install", () => {
    if (updateState.state !== "ready") return updateState;
    stopBackend();
    // Silent install, then relaunch: the installer is per-user, no prompt.
    autoUpdater.quitAndInstall(true, true);
    return updateState;
  });

  if (!updatable) return;
  autoUpdater.autoDownload = false;
  autoUpdater.autoInstallOnAppQuit = false;
  autoUpdater.allowPrerelease = app.getVersion().includes("-");
  autoUpdater.on("checking-for-update", () => setUpdateState({ state: "checking" }));
  autoUpdater.on("update-not-available", () => setUpdateState({ state: "current", checkedAt: Date.now() }));
  autoUpdater.on("update-available", (info) => setUpdateState({
    state: "available",
    version: info.version,
    releaseDate: info.releaseDate,
    size: (info.files || []).reduce((n, f) => n + (f.size || 0), 0),
  }));
  autoUpdater.on("download-progress", (p) => setUpdateState({
    state: "downloading", version: updateState.version, percent: p.percent, transferred: p.transferred, total: p.total,
  }));
  autoUpdater.on("update-downloaded", (info) => setUpdateState({ state: "ready", version: info.version }));
  autoUpdater.on("error", (err) => setUpdateState({ state: "error", message: err ? err.message : "update failed" }));
}

async function checkForUpdates() {
  if (!updatable || ["checking", "downloading", "ready"].includes(updateState.state)) return updateState;
  try {
    await autoUpdater.checkForUpdates();
  } catch (err) {
    setUpdateState({ state: "error", message: err.message });
  }
  return updateState;
}

async function createWindow() {
  await waitForBackend();

  mainWindow = new BrowserWindow({
    width: 1280,
    height: 860,
    minWidth: 720,
    minHeight: 560,
    title: "Aether Pay",
    icon: path.join(__dirname, "build", "icon.png"),
    webPreferences: {
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
      preload: path.join(__dirname, "preload.js"),
    },
  });

  // The same page a developer opens by hand against `go run
  // ./cmd/walletapi`; it talks to walletapi at http://localhost:8090.
  mainWindow.loadFile(path.join(__dirname, "..", "web", "aether-pay-desktop.html"), { query: { token: API_TOKEN } });

  // Explorer and release links open in the user's browser; the wallet
  // window itself never navigates away (it holds the API token).
  mainWindow.webContents.setWindowOpenHandler(({ url }) => {
    if (url.startsWith(EXPLORER_URL + "/") || url.startsWith(RELEASES_URL)) shell.openExternal(url);
    return { action: "deny" };
  });
  mainWindow.webContents.on("will-navigate", (event) => event.preventDefault());
  mainWindow.on("closed", () => {
    mainWindow = null;
  });
}

if (firstInstance) app.whenReady().then(async () => {
  setupUpdates();
  startBackend();
  await createWindow();
  if (updatable) {
    setTimeout(checkForUpdates, 5000);
    setInterval(checkForUpdates, UPDATE_CHECK_EVERY_MS);
  }

  app.on("activate", () => {
    if (BrowserWindow.getAllWindows().length === 0) createWindow();
  });
});

app.on("window-all-closed", () => {
  if (process.platform !== "darwin") app.quit();
});

app.on("before-quit", stopBackend);
