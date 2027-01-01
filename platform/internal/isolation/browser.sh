# Tests a page that this sandbox serves itself, in a headless browser, as a project with Playwright would.
mkdir -p /home/agent/work/page
cd /home/agent/work/page
cat >server.js <<'EOF'
const page = `<button onclick="this.textContent = 'clicked'">click</button>`;
require("http").createServer((_, res) => res.setHeader("Content-Type", "text/html").end(page)).listen(3000);
EOF
cat >playwright.config.js <<'EOF'
module.exports = {
  webServer: { command: "node server.js", url: "http://localhost:3000" },
  use: { baseURL: "http://localhost:3000", launchOptions: { executablePath: "/home/agent/.browser/chromium" } },
};
EOF
cat >page.spec.js <<'EOF'
const { test, expect } = require("@playwright/test");
test("button", async ({ page }) => {
  await page.goto("/");
  await page.getByRole("button").click();
  await expect(page.getByRole("button")).toHaveText("clicked");
  await page.screenshot({ path: "page.png" });
});
EOF
npm install --silent --no-save @playwright/test@1.66.1
npx playwright test
