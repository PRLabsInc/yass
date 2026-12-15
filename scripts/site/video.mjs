import { createServer } from 'node:http';
import { createReadStream, existsSync, statSync } from 'node:fs';
import { extname, join, normalize } from 'node:path';
import { launch } from '../lib/cdp.mjs';

const [siteDir] = process.argv.slice(2);
const types = { '.html': 'text/html; charset=utf-8', '.svg': 'image/svg+xml', '.png': 'image/png', '.webp': 'image/webp', '.mp4': 'video/mp4' };
const server = createServer((req, res) => {
  let rel = normalize(decodeURIComponent(new URL(req.url, 'http://x').pathname));
  if (rel.endsWith('/')) rel += 'index.html';
  const file = join(siteDir, rel);
  if (!file.startsWith(siteDir) || !existsSync(file) || statSync(file).isDirectory()) { res.writeHead(404).end(); return; }
  const size = statSync(file).size;
  const range = /bytes=(\d+)-(\d*)/.exec(req.headers.range || '');
  if (range) {
    const start = Number(range[1]), end = range[2] ? Number(range[2]) : size - 1;
    res.writeHead(206, { 'Content-Type': types[extname(file)] || 'application/octet-stream', 'Content-Range': `bytes ${start}-${end}/${size}`, 'Accept-Ranges': 'bytes', 'Content-Length': end - start + 1 });
    createReadStream(file, { start, end }).pipe(res);
    return;
  }
  res.writeHead(200, { 'Content-Type': types[extname(file)] || 'application/octet-stream', 'Accept-Ranges': 'bytes', 'Content-Length': size });
  createReadStream(file).pipe(res);
});
await new Promise(r => server.listen(8798, '127.0.0.1', r));
const page = await launch(9379, 1280, 900);
await page.send('Page.navigate', { url: 'http://127.0.0.1:8798/' });
await page.sleep(6000);
const r = await page.send('Runtime.evaluate', { returnByValue: true, expression: `JSON.stringify([...document.querySelectorAll('video')].map(v => ({ src: v.currentSrc.replace(location.origin, ''), h264: v.canPlayType('video/mp4; codecs="avc1.640028"'), readyState: v.readyState, paused: v.paused, currentTime: Math.round(v.currentTime * 10) / 10, duration: Math.round(v.duration * 10) / 10, width: v.videoWidth, error: v.error ? v.error.message : '' })))` });
console.log(r.result.value);
await page.close();
server.close();
