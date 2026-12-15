import assert from 'node:assert/strict';
import { readFileSync, readdirSync, existsSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import path from 'node:path';

const root = fileURLToPath(new URL('../../', import.meta.url));
const dist = path.join(root, 'apps/web/dist/fullweb');
const read = (name) => readFileSync(path.join(dist, name), 'utf8');
const manifest = JSON.parse(read('.vite/manifest.json'));
const graph = JSON.parse(read('.vite/chunk-graph.json'));
const entry = Object.values(manifest).find((item) => item.isEntry);
assert(entry, 'Full Web entry missing');
assert(
  Object.values(manifest).some((item) => item.isDynamicEntry),
  'lazy route missing'
);
const initial = new Set();
function walk(file) {
  if (initial.has(file)) return;
  initial.add(file);
  for (const dependency of graph[file].imports) walk(dependency);
}
walk(entry.file);
const initialModules = [...initial].flatMap((file) => graph[file].modules);
assert(
  !initialModules.some((id) => /ConsoleCarrier|\/features\/|codemirror|\/yaml\/|echarts/i.test(id)),
  'Bootstrap eagerly imports Console/heavy code'
);
assert(
  Object.values(graph).some((chunk) =>
    chunk.modules.some((id) => id.includes('ConsoleCarrier.tsx'))
  ),
  'Console seam not in same build'
);

// BootstrapHandler.loadingGraph() admits the lazy offline license dialog by
// its exact manifest key. Drift in the dialog path or the Vite root silently
// drops that entry to 404 on the pre-auth Bootstrap UI, so the real build must
// keep the key, both emitted assets, and a static closure free of Console and
// heavy feature code.
const licenseDialogKey = '../src/components/common/LicenseNoticesDialog.tsx';
const licenseDialog = manifest[licenseDialogKey];
assert(licenseDialog, `LicenseNoticesDialog manifest entry missing: ${licenseDialogKey}`);
assert(
  /^assets\/[^/]+\.js$/.test(licenseDialog.file || ''),
  `LicenseNoticesDialog JS chunk missing: ${licenseDialog.file}`
);
assert(
  Array.isArray(licenseDialog.css) &&
    licenseDialog.css.length > 0 &&
    licenseDialog.css.every((file) => /^assets\/[^/]+\.css$/.test(file)),
  `LicenseNoticesDialog CSS chunk missing: ${JSON.stringify(licenseDialog.css)}`
);
for (const file of [licenseDialog.file, ...(licenseDialog.css || [])]) {
  assert(
    existsSync(path.join(dist, file)),
    `missing LicenseNoticesDialog asset ${file}`
  );
}
const licenseDialogClosure = new Set();
function walkLicenseDialog(file) {
  if (licenseDialogClosure.has(file)) return;
  licenseDialogClosure.add(file);
  for (const dependency of graph[file].imports) walkLicenseDialog(dependency);
}
walkLicenseDialog(licenseDialog.file);
const licenseDialogModules = [...licenseDialogClosure].flatMap(
  (file) => graph[file].modules
);
assert(
  licenseDialogModules.some((id) => id.includes('LicenseNoticesDialog.tsx')),
  'LicenseNoticesDialog module missing from its own chunk'
);
assert(
  !licenseDialogModules.some((id) =>
    /ConsoleCarrier|\/features\/|codemirror|\/yaml\/|echarts/i.test(id)
  ),
  'LicenseNoticesDialog statically imports Console/heavy code'
);
const emitted = readdirSync(path.join(dist, 'assets'));
assert(emitted.filter((name) => name.endsWith('.js')).length >= 2, 'JS not split');
assert(emitted.filter((name) => name.endsWith('.css')).length >= 2, 'CSS not split');
assert(
  emitted.some((name) => name.endsWith('.svg')),
  'static asset not split'
);
assert(read('index.html').includes('./assets/'), 'HTML must reference external assets');
assert(!read('index.html').includes('data:image'), 'Full Web assets were inlined');
const fullWebHtml = read('index.html');
const fullWebLinks = fullWebHtml.match(/<link\b[^>]*>/gi) || [];
const fullWebSvgFaviconLink = fullWebLinks.find(
  (tag) => /\brel=["']icon["']/i.test(tag) && /\btype=["']image\/svg\+xml["']/i.test(tag)
);
const fullWebSvgFaviconHref = fullWebSvgFaviconLink?.match(
  /\bhref="(\.\/assets\/favicon-[A-Za-z0-9_-]{8,}\.svg)"/
)?.[1];
assert(
  fullWebSvgFaviconHref,
  'Full Web must link a double-quoted hashed ./assets/favicon-<hash>.svg'
);
const fullWebSvgFaviconPath = path.join(dist, fullWebSvgFaviconHref.replace(/^\.\//, ''));
assert(
  existsSync(fullWebSvgFaviconPath),
  `missing Full Web SVG favicon asset ${fullWebSvgFaviconHref}`
);
const canonicalFaviconSvg = readFileSync(
  path.join(root, 'apps/web/src/assets/brand/favicon.svg')
);
assert.equal(
  Buffer.compare(readFileSync(fullWebSvgFaviconPath), canonicalFaviconSvg),
  0,
  'Full Web SVG favicon must match canonical apps/web/src/assets/brand/favicon.svg'
);
const fullWebIcoFaviconLink = fullWebLinks.find(
  (tag) =>
    /\brel=["']icon["']/i.test(tag) &&
    /\bhref=["']\/favicon\.ico(?:\?[^"']*)?["']/i.test(tag)
);
assert(fullWebIcoFaviconLink, 'Full Web must keep /favicon.ico fallback link');
for (const item of Object.values(manifest)) {
  for (const file of [item.file, ...(item.css || []), ...(item.assets || [])])
    assert(existsSync(path.join(dist, file)), `missing dist resource ${file}`);
}
const panelDir = path.join(root, 'apps/web/dist/panel');
const panel = readFileSync(path.join(panelDir, 'management.html'), 'utf8');
assert.deepEqual(
  readdirSync(panelDir),
  ['management.html'],
  'Panel Lite must be one HTML artifact'
);
assert(
  !/(?:src|href)=["'](?:\.\/)?assets\//.test(panel),
  'Panel references runtime sibling resources'
);
assert(panel.includes('<script') && panel.includes('<style'), 'Panel JS/CSS missing');

// The offline license notices are serialized into the single-file Panel JS
// bundle. Every notice string must remain inert inside the inline `<script>`
// element: an unescaped case-insensitive `</script` terminator in the payload
// would end the script early and leak the rest of the bundle into the HTML
// document, and an unescaped `<!--` would switch the tokenizer into script
// data escaped state. The license plugin escapes `</script` (any case) and
// `<!--`, and vite-plugin-singlefile re-escapes the inlined code, so each
// script body must contain neither and must close with only markup or
// whitespace after its closing tag.
{
  const lowerPanel = panel.toLowerCase();
  let cursor = 0;
  let scriptCount = 0;
  for (;;) {
    const open = lowerPanel.indexOf('<script', cursor);
    if (open === -1) break;
    const tagEnd = panel.indexOf('>', open);
    assert(tagEnd !== -1, 'Panel inline script opening tag is unterminated');
    const close = lowerPanel.indexOf('</script', tagEnd);
    assert(close !== -1, 'Panel inline script closing tag missing');
    const closeEnd = panel.indexOf('>', close);
    assert(closeEnd !== -1, 'Panel inline script closing tag is unterminated');
    const body = panel.slice(tagEnd + 1, close);
    assert(
      !/<\/script/i.test(body),
      'Panel inline script body contains an unescaped case-insensitive </script terminator'
    );
    assert(
      !body.includes('<!--'),
      'Panel inline script body contains an unescaped HTML comment opener'
    );
    scriptCount += 1;
    let next = closeEnd + 1;
    while (next < panel.length && /\s/.test(panel[next])) next += 1;
    assert(
      next >= panel.length || panel[next] === '<',
      'Panel inline script contains an unescaped case-insensitive </script terminator'
    );
    cursor = closeEnd + 1;
  }
  assert(scriptCount > 0, 'Panel inline script missing');
}

// Panel Lite must remain portable to a CPA host that does not own CPAMP's
// fixed root brand routes. Bind the embedded iOS icon to the canonical PNG.
const appleTouchIcon = readFileSync(
  path.join(root, 'apps/manager-server/internal/httpapi/web/apple-touch-icon.png')
);
const touchLinks = (panel.match(/<link\b[^>]*>/gi) || []).filter((tag) =>
  /\brel=["']apple-touch-icon["']/i.test(tag)
);
assert.equal(touchLinks.length, 1, 'Panel must declare exactly one Apple touch icon');
assert(
  /\bsizes=["']180x180["']/i.test(touchLinks[0]),
  'Panel Apple touch icon size is missing'
);
const touchHref = touchLinks[0].match(/\bhref=["']([^"']+)["']/i)?.[1];
assert.equal(
  touchHref,
  'data:image/png;base64,' + appleTouchIcon.toString('base64'),
  'Panel Apple touch icon must embed the canonical PNG'
);
const faviconIco = readFileSync(
  path.join(root, 'apps/manager-server/internal/httpapi/web/favicon.ico')
);
const iconLinks = (panel.match(/<link\b[^>]*>/gi) || []).filter((tag) =>
  /\brel=["']icon["']/i.test(tag)
);
const svgIconLink = iconLinks.find((tag) => /\btype=["']image\/svg\+xml["']/i.test(tag));
const icoIconLink = iconLinks.find((tag) => /\btype=["']image\/x-icon["']/i.test(tag));
assert(svgIconLink, 'Panel must declare an SVG favicon');
assert.equal(
  svgIconLink.match(/\bhref=["']([^"']+)["']/i)?.[1],
  'data:image/svg+xml;base64,' + canonicalFaviconSvg.toString('base64'),
  'Panel SVG favicon must embed the canonical favicon.svg'
);
assert(icoIconLink, 'Panel must declare an ICO fallback favicon');
assert.equal(
  icoIconLink.match(/\bhref=["']([^"']+)["']/i)?.[1],
  'data:image/x-icon;base64,' + faviconIco.toString('base64'),
  'Panel ICO favicon must embed the canonical favicon.ico'
);
assert(
  !panel.includes('/usage-service/updates') && !panel.includes('/usage-service/runtime/updates'),
  'Panel retained Manager update transport'
);
console.log(
  JSON.stringify(
    {
      fullWebEntry: entry.file,
      lazyRoutes: Object.values(manifest)
        .filter((item) => item.isDynamicEntry)
        .map((item) => item.file),
      assets: emitted,
      initialModuleCount: initialModules.length,
      panel: 'single-file management.html',
    },
    null,
    2
  )
);
