// A v1 deployment lists only base desktops (gnome, kde, ...), so a catalog
// flavor such as gnome-hwe or gnome-nvidia is not one of its edition buttons.
// An explicit ?image= link to such a target must survive the catalog
// snapshot arriving: clearing it mid-inspect made every autorun of those
// cells stop at "The selected image is no longer available or has changed".
const { test, expect } = require("@playwright/test");
require("./legacy-deployment").useLegacyDeployment(test);
const catalog = require("../../app/public/catalog-snapshot.json");

function snapshotWithExtraFlavor() {
  const doc = structuredClone(catalog);
  const base = doc.targets.find((t) => t.targetKey === "dakota:gnome:linux/amd64");
  for (const flavor of ["gnome-hwe", "gnome-nvidia"]) {
    const extra = structuredClone(base);
    extra.target.flavor = flavor;
    extra.targetKey = `dakota:${flavor}:linux/amd64`;
    extra.publication = {
      repository: "ghcr.io/projectbluefin/dakota",
      tag: flavor,
      ref: `ghcr.io/projectbluefin/dakota:${flavor}`,
    };
    doc.targets.push(extra);
  }
  return doc;
}

test.describe("v1 deployment, explicit catalog flavor", () => {
  test.beforeEach(async ({ page }) => {
    await page.route("**/catalog-snapshot.json", (route) => route.fulfill({ json: snapshotWithExtraFlavor() }));
  });

  for (const image of ["dakota:gnome-hwe", "dakota:gnome-nvidia"]) {
    test(`keeps ${image} after the catalog loads`, async ({ page }) => {
      await page.goto(`/?image=${encodeURIComponent(image)}`);
      await page.evaluate(() => loadCatalogSnapshot());
      await expect(page.locator("#image")).toHaveValue(image);
    });
  }

  test("still clears an explicit ref with no catalog entry", async ({ page }) => {
    await page.goto(`/?image=${encodeURIComponent("dakota:no-such-flavor")}`);
    await page.evaluate(() => loadCatalogSnapshot());
    await expect(page.locator("#image")).toHaveValue("");
  });
});
