// The gate specs need a target the catalog refuses. Serve the committed
// snapshot with the Dakota GNOME linux/amd64 target guaranteed unqualified
// (status: unqualified, reason: no-qualification-receipt). UI state-machine
// tests only; real admission is tested without this route (verify-catalog.py,
// app tests).
const catalog = require('../../app/public/catalog-snapshot.json');

const UNQUALIFIED_KEY = 'dakota:gnome:linux/amd64';

async function unqualifiedDakotaCatalog(page) {
  const doc = structuredClone(catalog);
  const entry = doc.targets.find((target) => target.targetKey === UNQUALIFIED_KEY);
  entry.qualification = {
    browser: null, qualifiedAt: null, reason: 'no-qualification-receipt',
    receiptDigest: null, resources: null, status: 'unqualified',
  };
  await page.route('**/catalog-snapshot.json', (route) => route.fulfill({ json: doc }));
  return doc;
}

module.exports = { unqualifiedDakotaCatalog, unqualifiedSkipjackCatalog: unqualifiedDakotaCatalog };
