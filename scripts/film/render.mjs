import { spawn } from 'node:child_process';
import { mkdirSync, writeFileSync } from 'node:fs';
import { launch } from '../lib/cdp.mjs';

const [dir, mode, a, b, c] = process.argv.slice(2);
const page0 = process.env.FILM_PAGE || 'film.html';
const page = await launch(9377, 1920, 1080);
await page.send('Emulation.setDeviceMetricsOverride', { width: 1920, height: 1080, deviceScaleFactor: 1, mobile: false });
await page.send('Page.navigate', { url: 'file://' + dir + '/' + page0 });
await page.sleep(1200);
await page.send('Runtime.evaluate', { expression: 'document.fonts.ready.then(()=>1)', awaitPromise: true });
const shot = async t => {
  await page.send('Runtime.evaluate', { expression: 'setT(' + t + ');new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r)))', awaitPromise: true });
  const r = await page.send('Page.captureScreenshot', { format: 'png' });
  return Buffer.from(r.data, 'base64');
};
if (mode === 'stills') {
  const out = b || dir + '/stills';
  mkdirSync(out, { recursive: true });
  for (const t of a.split(',')) writeFileSync(out + '/s' + t + '.png', await shot(parseFloat(t)));
} else {
  const dur = parseFloat(a), fps = parseInt(b), outp = c;
  const ff = spawn('ffmpeg', ['-y', '-loglevel', 'error', '-f', 'image2pipe', '-framerate', String(fps), '-i', '-', '-c:v', 'libx264', '-preset', 'slow', '-crf', '24', '-pix_fmt', 'yuv420p', '-movflags', '+faststart', '-an', outp], { stdio: ['pipe', 'inherit', 'inherit'] });
  const n = Math.round(dur * fps);
  for (let f = 0; f < n; f++) { const buf = await shot(f / fps); if (!ff.stdin.write(buf)) await new Promise(r => ff.stdin.once('drain', r)); }
  ff.stdin.end();
  const code = await new Promise(r => ff.on('close', r));
  console.log('frames', n, 'ffmpeg exit', code);
  if (code !== 0) process.exitCode = 1;
}
await page.close();
