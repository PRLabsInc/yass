import { createServer } from 'node:http';
import { createReadStream, existsSync, mkdirSync, statSync, writeFileSync } from 'node:fs';
import { extname, join, normalize } from 'node:path';
import { launch } from '../lib/cdp.mjs';

const [siteDir, outDir, pagePath = '/'] = process.argv.slice(2);
const types = { '.html': 'text/html; charset=utf-8', '.css': 'text/css', '.js': 'text/javascript', '.svg': 'image/svg+xml', '.png': 'image/png', '.webp': 'image/webp', '.mp4': 'video/mp4', '.json': 'application/json', '.txt': 'text/plain', '.xml': 'application/xml', '.woff2': 'font/woff2' };
const server = createServer((req, res) => {
  let rel = normalize(decodeURIComponent(new URL(req.url, 'http://x').pathname));
  if (rel.endsWith('/')) rel += 'index.html';
  let file = join(siteDir, rel);
  if (!file.startsWith(siteDir)) { res.writeHead(403).end(); return; }
  if (!existsSync(file) && existsSync(file + '.html')) file += '.html';
  if (!existsSync(file) || statSync(file).isDirectory()) { res.writeHead(404).end('not found'); return; }
  res.writeHead(200, { 'Content-Type': types[extname(file)] || 'application/octet-stream' });
  createReadStream(file).pipe(res);
});
await new Promise(r => server.listen(8797, '127.0.0.1', r));
mkdirSync(outDir, { recursive: true });

const page = await launch(9378, 1280, 900);
await page.send('Page.enable');
await page.send('Runtime.enable');
await page.send('Network.enable');
await page.send('Log.enable');
let problems = [];
page.on(m => {
  if (m.method === 'Runtime.exceptionThrown') problems.push('exception: ' + (m.params.exceptionDetails.exception?.description || m.params.exceptionDetails.text).split('\n')[0]);
  if (m.method === 'Runtime.consoleAPICalled' && m.params.type === 'error') problems.push('console: ' + m.params.args.map(x => x.value ?? x.description ?? '').join(' ').slice(0, 200));
  if (m.method === 'Log.entryAdded' && m.params.entry.level === 'error') problems.push('log: ' + m.params.entry.text.slice(0, 200) + ' ' + (m.params.entry.url || ''));
  if (m.method === 'Network.loadingFailed' && !m.params.canceled) problems.push('request failed: ' + m.params.errorText);
});
const evaluate = async expression => (await page.send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })).result?.value;
const report = [];
for (const scheme of ['light', 'dark']) {
  for (const width of (process.env.SHOT_WIDTHS || '1280,768,375').split(',').map(Number)) {
    problems = [];
    await page.send('Emulation.setDeviceMetricsOverride', { width, height: Number(process.env.SHOT_HEIGHT || 900), deviceScaleFactor: 1, mobile: width < 768 });
    await page.send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-color-scheme', value: scheme }, { name: 'prefers-reduced-motion', value: 'reduce' }] });
    await page.send('Page.navigate', { url: 'http://127.0.0.1:8797' + pagePath });
    await page.sleep(2500);
    const info = await evaluate(`document.fonts.ready.then(() => ({
      innerWidth: window.innerWidth,
      scrollWidth: document.documentElement.scrollWidth,
      height: document.documentElement.scrollHeight,
      fonts: [...document.fonts].filter(f => f.status === 'loaded').map(f => f.family.replace(/"/g, '')).filter((v, i, a) => a.indexOf(v) === i),
      fontsFailed: [...document.fonts].filter(f => f.status === 'error').length,
      brokenImages: [...document.images].filter(i => i.complete && i.naturalWidth === 0).map(i => i.currentSrc || i.src),
      title: document.title,
    }))`);
    const height = Math.min(info.height, 16000);
    const shot = await page.send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: true, clip: { x: 0, y: 0, width, height, scale: 1 } });
    const name = `${scheme}-${width}.png`;
    writeFileSync(join(outDir, name), Buffer.from(shot.data, 'base64'));
    report.push({ shot: name, scheme, width, ...info, overflow: info.scrollWidth > info.innerWidth, problems: [...new Set(problems)] });
  }
}
writeFileSync(join(outDir, 'report.json'), JSON.stringify(report, null, 2));
for (const r of report) console.log(r.shot, 'overflow=' + r.overflow, 'fonts=' + r.fonts.length, 'broken images=' + r.brokenImages.length, 'problems=' + r.problems.length);
await page.close();
server.close();
if (report.some(r => r.overflow || r.brokenImages.length || r.problems.length || r.fontsFailed)) process.exitCode = 1;
