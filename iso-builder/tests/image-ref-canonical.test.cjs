const {test}=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs');
const path=require('node:path');
const vm=require('node:vm');

// Slice the canonical-ref block out of app.js (browser globals unavailable in
// node); the block is self-contained by construction.
const source=fs.readFileSync(path.join(__dirname,'../app/public/app.js'),'utf8');
const block=source.slice(source.indexOf('// The default relay fronts ghcr.io'),source.indexOf('// ── Image picker'));
assert.ok(block.includes('function canonicalInstallRef(')&&block.includes('function sameImageRef('));
const context={};
vm.createContext(context);
vm.runInContext(block,context);
const {canonicalInstallRef,sameImageRef}=context;

test('relay default matches the SHIM initializer it must shadow',()=>{
  const init=source.match(/let SHIM = "([^"]+)"/);
  const pinned=source.match(/const DEFAULT_RELAY = "([^"]+)"/);
  assert.ok(init&&pinned);
  assert.equal(pinned[1],init[1]);
});

for (const [raw,registry,image,want] of [
  ['tuna-os/skipjack:gnome','https://relay.tunaos.org','tuna-os/skipjack:gnome','ghcr.io/tuna-os/skipjack:gnome'],
  ['ghcr.io/tuna-os/skipjack:gnome','https://relay.tunaos.org','tuna-os/skipjack:gnome','ghcr.io/tuna-os/skipjack:gnome'],
  ['skipjack:gnome','https://relay.tunaos.org','tuna-os/skipjack:gnome','ghcr.io/tuna-os/skipjack:gnome'],
  ['quay.io/example/os:stable','https://quay.io','example/os:stable','quay.io/example/os:stable'],
  ['registry.example.org:5000/a/b:c','https://registry.example.org:5000','a/b:c','registry.example.org:5000/a/b:c'],
  ['tuna-os/skipjack:gnome','https://relay.example.org','tuna-os/skipjack:gnome','tuna-os/skipjack:gnome'],
  ['  tuna-os/x:y  ','https://relay.tunaos.org','tuna-os/x:y','ghcr.io/tuna-os/x:y'],
]) test(`canonical ${JSON.stringify(raw)} via ${registry}`,()=>{
  assert.equal(canonicalInstallRef(raw,registry,image),want);
});

for (const [a,b,want] of [
  ['ghcr.io/tuna-os/x:y','tuna-os/x:y',true],
  ['tuna-os/x:y','ghcr.io/tuna-os/x:y',true],
  ['tuna-os/x:y','tuna-os/x:y',true],
  ['ghcr.io/tuna-os/x:y','ghcr.io/tuna-os/x:y',true],
  ['tuna-os/x:y','tuna-os/z:y',false],
  ['quay.io/a:b','tuna-os/a:b',false],
  ['','tuna-os/x:y',false],
]) test(`sameImageRef ${JSON.stringify(a)} ${JSON.stringify(b)}`,()=>{
  assert.equal(sameImageRef(a,b),want);
});

function formMatchHarness() {
  const catalogSnapshot = require('../app/public/catalog-snapshot.json');
  const slice = (startMarker, endMarker) => {
    const start = source.indexOf(startMarker);
    const end = source.indexOf(endMarker, start);
    assert.ok(start >= 0 && end > start, `missing ${startMarker}..${endMarker}`);
    return source.slice(start, end);
  };
  const state = { image: 'dakota:gnome', platform: 'linux/amd64', shim: 'https://relay.tunaos.org' };
  const ctx = {
    SHIM: state.shim,
    catalogSnapshot,
    normalizePlatformForVariant: (_v, p) => p || 'linux/amd64',
    currentPlatform: () => state.platform,
    $: (id) => (id === 'image' ? { value: state.image } : null),
  };
  vm.createContext(ctx);
  vm.runInContext([
    slice('function parseImage(', '// ── Image picker'),
    slice('function findCatalogEntry(', 'function deepFreeze('),
    slice('function resolveImageForForm(', 'function buildRequestFromForm('),
    slice('function operationMatchesForm(', 'function invalidateOperation('),
  ].join('\n'), ctx);
  return { ctx, state };
}

test('operationMatchesForm accepts short catalog refs whose publication differs from variant:flavor', () => {
  const { ctx, state } = formMatchHarness();
  const resolved = ctx.resolveImageForForm('dakota:gnome');
  assert.equal(resolved.installImage, 'ghcr.io/projectbluefin/dakota:stable');
  assert.equal(resolved.image, 'projectbluefin/dakota:stable');
  assert.equal(resolved.catalogEntry?.targetKey, 'dakota:gnome:linux/amd64');

  const op = {
    platform: 'linux/amd64',
    request: {
      image: resolved.installImage,
      registry: resolved.registry,
      target: { variant: 'dakota', flavor: 'gnome', platform: 'linux/amd64' },
    },
  };
  assert.equal(ctx.operationMatchesForm(op), true);

  state.image = 'dakota-nvidia:gnome';
  assert.equal(ctx.operationMatchesForm(op), false);

  state.image = 'dakota:gnome';
  state.platform = 'linux/arm64';
  assert.equal(ctx.operationMatchesForm(op), false);

  state.platform = 'linux/amd64';
  ctx.SHIM = 'https://custom-relay.invalid';
  assert.equal(ctx.operationMatchesForm(op), false);
});

test('operationMatchesForm accepts published refs and rejects edits for renamed Dakota targets', () => {
  const { ctx, state } = formMatchHarness();
  state.image = 'projectbluefin/dakota-nvidia:stable';
  const resolved = ctx.resolveImageForForm(state.image);
  assert.equal(resolved.installImage, 'ghcr.io/projectbluefin/dakota-nvidia:stable');
  assert.equal(resolved.catalogEntry?.targetKey, 'dakota-nvidia:gnome:linux/amd64');

  const op = {
    platform: 'linux/amd64',
    request: {
      image: resolved.installImage,
      registry: resolved.registry,
      target: { variant: 'dakota-nvidia', flavor: 'gnome', platform: 'linux/amd64' },
    },
  };
  assert.equal(ctx.operationMatchesForm(op), true);

  state.image = 'ghcr.io/projectbluefin/dakota-nvidia:stable';
  assert.equal(ctx.operationMatchesForm(op), true);

  state.image = 'projectbluefin/dakota-gaming:stable';
  assert.equal(ctx.operationMatchesForm(op), false);
});
