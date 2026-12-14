// Stages shared assets into renderer/ so the Tauri frontendDist is self-contained.
const fs = require('fs');
const path = require('path');
const root = path.join(__dirname, '..');
const pairs = [
  ['assets/fonts', 'renderer/assets/fonts'],
];
for (const [src, dst] of pairs) {
  const s = path.join(root, src);
  const d = path.join(root, dst);
  fs.mkdirSync(d, { recursive: true });
  for (const f of fs.readdirSync(s)) {
    fs.copyFileSync(path.join(s, f), path.join(d, f));
  }
}
console.log('frontend assets staged');