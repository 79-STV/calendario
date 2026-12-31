// Prueba de extremo a extremo: programa real + interfaz en Chrome sin pantalla.
// Uso: node tests/e2e.mjs /ruta/a/chrome-headless-shell [--shots]
import { spawn, execFileSync } from "node:child_process";
import { mkdirSync, rmSync, readFileSync, existsSync, readdirSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { join, resolve } from "node:path";

const chromePath = process.argv[2];
const shots = process.argv.includes("--shots");
if (!chromePath) { console.error("Falta la ruta del navegador"); process.exit(2); }

const work = resolve(".e2e-work");
rmSync(work, { recursive: true, force: true });
mkdirSync(join(work, "card", "roms", "gba"), { recursive: true });
mkdirSync(join(work, "profile"), { recursive: true });
const bin = join(work, "x7loader");
execFileSync("go", ["build", "-o", bin, "."], { stdio: "inherit" });

const results = [];
const check = (n, c, extra) => { results.push((c ? "PASS " : "FAIL ") + n + (c ? "" : "  -> " + JSON.stringify(extra))); };
const sleep = ms => new Promise(r => setTimeout(r, ms));

// Servidor de origen para las descargas
const payload = "GAMEDATA".repeat(20000);
const src = createServer((req, res) => {
  if (req.url === "/index.html") {
    res.setHeader("Content-Type", "text/html");
    res.end(`<a href="/g/Hurdler.p8.png">a</a> <a href="/g/Sonic.zip">b</a> <a href="/g/notes.txt">c</a>`);
  } else if (req.url.startsWith("/g/")) {
    res.setHeader("Content-Type", "application/octet-stream");
    res.end(payload);
  } else { res.statusCode = 404; res.end("no"); }
});
await new Promise(r => src.listen(0, "127.0.0.1", r));
const srcPort = src.address().port;

const server = spawn(bin, [], { env: { ...process.env, X7_NO_LAUNCH: "1", X7_TEST_ROOT: join(work, "card", "roms") }, stdio: ["ignore", "pipe", "inherit"] });
const pageUrl = await new Promise(res => { let buf = ""; server.stdout.on("data", d => { buf += d; const m = buf.match(/http:\/\/127\.0\.0\.1:\d+\//); if (m) res(m[0]); }); });

const chrome = spawn(chromePath, ["--no-sandbox", "--disable-gpu", "--allow-file-access-from-files", `--user-data-dir=${join(work, "profile")}`, "--remote-debugging-port=9411", "--window-size=1400,1100", "about:blank"], { stdio: "ignore" });
let code = 1;
try {
  let target;
  for (let i = 0; i < 50 && !target; i++) { try { target = (await (await fetch("http://127.0.0.1:9411/json/list")).json()).find(t => t.type === "page"); } catch { await sleep(200); } }
  const ws = new WebSocket(target.webSocketDebuggerUrl);
  await new Promise(r => ws.addEventListener("open", r));
  let id = 0; const pend = new Map();
  ws.addEventListener("message", m => { const d = JSON.parse(m.data); if (d.id && pend.has(d.id)) pend.get(d.id)(d); });
  const send = (method, params = {}) => new Promise(r => { const i = ++id; pend.set(i, r); ws.send(JSON.stringify({ id: i, method, params })); });
  const ev = async expr => { const r = await send("Runtime.evaluate", { expression: expr, awaitPromise: true, returnByValue: true }); if (r.result?.exceptionDetails) throw new Error(JSON.stringify(r.result.exceptionDetails.exception?.description || r.result.exceptionDetails)); return r.result?.result?.value; };
  const shot = async name => { if (!shots) return; const r = await send("Page.captureScreenshot", { format: "png" }); writeFileSync(join("tests", name), Buffer.from(r.result.data, "base64")); };
  await send("Emulation.setDeviceMetricsOverride", { width: 1400, height: 1100, deviceScaleFactor: 1, mobile: false });
  await send("Page.navigate", { url: pageUrl });
  await sleep(1200);

  // 1. detección automática de la tarjeta
  check("tarjeta detectada sola", await ev("window.__x7.state.root !== null"), await ev("document.getElementById('cardState').textContent"));
  check("mapa conoce carpeta gba", await ev("window.__x7.state.cardCounts.gba === 0"));
  check("espacio libre leído", await ev("window.__x7.state.free > 0"));

  // 2. copia de juegos (archivos y carpeta)
  await ev(`(async () => {
    const X = window.__x7;
    const F = (n, s) => new File(['x'.repeat(s)], n);
    X.addEntries([
      {path: 'Pokemon Emerald.gba', file: F('a', 3000)},
      {path: 'Zelda.nds', file: F('a', 10)},
      {path: 'Tomb Raider/TR.cue', file: F('a', 10)},
      {path: 'Tomb Raider/TR.bin', file: F('a', 400000)},
      {path: 'snes/Mario.sfc', file: F('a', 500)},
    ]);
    await X.doCopy();
  })()`);
  const card = join(work, "card", "roms");
  check("Emerald copiado", existsSync(join(card, "gba", "Pokemon Emerald.gba")) && readFileSync(join(card, "gba", "Pokemon Emerald.gba")).length === 3000);
  check("carpeta Tomb Raider en psx", existsSync(join(card, "psx", "Tomb Raider", "TR.bin")) && readFileSync(join(card, "psx", "Tomb Raider", "TR.bin")).length === 400000);
  check("Mario en snes", existsSync(join(card, "snes", "Mario.sfc")));
  check("DS no se copió", !existsSync(join(card, "gba", "Zelda.nds")) && !readdirSync(card).some(d => existsSync(join(card, d, "Zelda.nds"))));
  check("sin temporales", !readdirSync(join(card, "gba")).some(n => n.endsWith(".x7part")));
  await shot("shot-games.png");

  // 3. descargas: página con enlaces
  await ev("(document.getElementById('tabDl').click(), true)");
  await ev(`(async () => { document.getElementById('pageUrl').value = 'http://127.0.0.1:${srcPort}/index.html'; await window.__x7.findLinks(); })()`);
  check("encontró 2 enlaces de juego", (await ev("window.__x7.dl.items.map(i => i.name).join('|')")) === "Hurdler.p8.png|Sonic.zip", await ev("window.__x7.dl.items.map(i => i.name).join('|')"));
  check("p8.png asignado a pico8, zip sin sistema", (await ev("window.__x7.dl.items.map(i => i.sys).join('|')")) === "pico8|");
  // pegar enlaces directos
  await ev(`(() => { const X = window.__x7; X.addLinks(X.parseLinks('http://127.0.0.1:${srcPort}/g/Direct.gba\\nbasura\\nhttp://127.0.0.1:${srcPort}/g/Hurdler.p8.png')); return true; })()`);
  check("duplicado ignorado", (await ev("window.__x7.dl.items.length")) === 3);
  // sin sistema no debe descargar el zip
  await ev("(window.__x7.dl.items.find(i => i.name === 'Sonic.zip').sys = 'mame', true)");
  await ev("window.__x7.startDownloads()");
  for (let i = 0; i < 40; i++) { await sleep(150); const done = await ev("window.__x7.dl.jobs.length === 3 && window.__x7.dl.jobs.every(j => j.state === 'listo')"); if (done) break; }
  check("3 descargas listas", await ev("window.__x7.dl.jobs.length === 3 && window.__x7.dl.jobs.every(j => j.state === 'listo')"), await ev("JSON.stringify(window.__x7.dl.jobs)"));
  check("Hurdler en pico8", existsSync(join(card, "pico8", "Hurdler.p8.png")) && readFileSync(join(card, "pico8", "Hurdler.p8.png")).length === payload.length);
  check("Sonic en mame", existsSync(join(card, "mame", "Sonic.zip")));
  check("Direct en gba", existsSync(join(card, "gba", "Direct.gba")));
  check("conteo del mapa se actualizó", await ev("window.__x7.state.cardCounts.pico8 === 1"), await ev("JSON.stringify(window.__x7.state.cardCounts.pico8)"));
  await shot("shot-downloads.png");

  // 4. al cerrar la ventana (la página se descarga) el programa termina solo
  await send("Page.navigate", { url: "about:blank" });
  const exited = await new Promise(res => { const t = setTimeout(() => res(false), 12000); server.on("exit", () => { clearTimeout(t); res(true); }); });
  check("el programa se cierra tras cerrar la ventana", exited);
  ws.close();
  console.log(results.join("\n"));
  code = results.some(r => r.startsWith("FAIL")) ? 1 : 0;
} catch (e) {
  console.log(results.join("\n")); console.log("ERROR " + e.stack);
} finally {
  chrome.kill(); server.kill(); src.close();
  await sleep(800);
  rmSync(work, { recursive: true, force: true, maxRetries: 10, retryDelay: 300 });
}
process.exit(code);
