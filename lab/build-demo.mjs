import { mkdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const labDir = path.dirname(fileURLToPath(import.meta.url));
const docsDir = path.resolve(labDir, '..', 'docs');
const evidence = JSON.parse(await readFile(path.join(labDir, 'evidence', 'run.json'), 'utf8'));
const template = await readFile(path.join(labDir, 'demo.template.html'), 'utf8');
const replay = template.replace('/* RUN_DATA */', () =>
  JSON.stringify(evidence).replaceAll('<', '\\u003c'));

await mkdir(docsDir, { recursive: true });
await Promise.all([
  writeFile(path.join(labDir, 'holdpoint.html'), replay),
  writeFile(path.join(docsDir, 'index.html'), replay),
]);
