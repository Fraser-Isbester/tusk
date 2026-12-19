# Changelog

## [0.3.0](https://github.com/Fraser-Isbester/tusk/compare/v0.2.2...v0.3.0) (2026-12-19)


### Features

* add --version and stamp version/commit via ldflags ([#60](https://github.com/Fraser-Isbester/tusk/issues/60)) ([2fb4549](https://github.com/Fraser-Isbester/tusk/commit/2fb454998227bd806d355f8bb94d4d053e32d51c))
* add branding website with GitHub Pages deployment ([86fe247](https://github.com/Fraser-Isbester/tusk/commit/86fe2479a7901665f0552a28f113adabc6b7465c))
* add CI workflow and linters configuration for improved code quality ([4e18b69](https://github.com/Fraser-Isbester/tusk/commit/4e18b691053a311be00ba0a8d5dd031d8b71a738))
* add help command and display help panel with navigation and command hints ([be76023](https://github.com/Fraser-Isbester/tusk/commit/be76023416fe31a8039f6a9016f1f8fae6696e17))
* blink the cell that caused a row to be red ([1fff342](https://github.com/Fraser-Isbester/tusk/commit/1fff3420e9f6de7a0dd366ab2c54a1ecba715acd))
* blue borders, persistent filter box, two-column detail info, violations pane ([6b9b4c2](https://github.com/Fraser-Isbester/tusk/commit/6b9b4c27701ada7bfa17ae02dd648abfa180e761))
* CEL-based rules engine with breach tracking and TUI views ([c799d18](https://github.com/Fraser-Isbester/tusk/commit/c799d18603039acb975c934396f966c6c1911a1f))
* completed queries shown in grey below active ones ([e69b419](https://github.com/Fraser-Isbester/tusk/commit/e69b4191cb43fda09c1aa1fcf4d9af48444e17f5))
* completed transactions shown in grey below active ones ([e9c954f](https://github.com/Fraser-Isbester/tusk/commit/e9c954f335eb2adbd692032ce1cae1ce7b4e07f4))
* credential sources — pgpass, service file, and password_command ([#69](https://github.com/Fraser-Isbester/tusk/issues/69)) ([72f4f92](https://github.com/Fraser-Isbester/tusk/commit/72f4f92af669004b63735d78f201614d354684a7))
* detail views and Enter navigation ([c509023](https://github.com/Fraser-Isbester/tusk/commit/c50902325680e4384e12f0ed3c864bdded109e21))
* first-run setup screen + VPC-aware connection management ([#11](https://github.com/Fraser-Isbester/tusk/issues/11)) ([#12](https://github.com/Fraser-Isbester/tusk/issues/12)) ([21e8e0a](https://github.com/Fraser-Isbester/tusk/commit/21e8e0a6f552c5b78cf8b8e3f2f9f0a9ba492b5f))
* interactive Activity pane, separate tx detail, manual action copilot ([129b16d](https://github.com/Fraser-Isbester/tusk/commit/129b16d9f2406995d753a54e4dbb68219450ac96))
* k9s-style real-time filter with bordered input ([68f2f4f](https://github.com/Fraser-Isbester/tusk/commit/68f2f4f08e52029ab6e3443e85e3e9be42051024))
* k9s-style visual polish — tab bar, table borders, split-pane details ([04366cd](https://github.com/Fraser-Isbester/tusk/commit/04366cdde8f01d41dd1c9a6dd5b3fac3b21cd548))
* live detail views, SQL highlighting, statement counts ([fc3871c](https://github.com/Fraser-Isbester/tusk/commit/fc3871c0953ca8a409f2fd87fc6173f2be83aef5))
* operational views — slow queries, transactions, locks, indexes ([4929757](https://github.com/Fraser-Isbester/tusk/commit/4929757396a1fadf15cf615b25348e2883f48c9f))
* privilege check and tusk doctor ([#75](https://github.com/Fraser-Isbester/tusk/issues/75)) ([f9477d5](https://github.com/Fraser-Isbester/tusk/commit/f9477d5130f2d6e3f34bba56c8eee61be06a2970))
* query hash, blocked-by, lock counts, bordered prompts ([3225ed7](https://github.com/Fraser-Isbester/tusk/commit/3225ed7dbb9bc8e4f52f71b02aa9bd6da6be9880))
* readonly profiles block every cancel/terminate path ([#77](https://github.com/Fraser-Isbester/tusk/issues/77)) ([db1f78d](https://github.com/Fraser-Isbester/tusk/commit/db1f78ddae3ed9f75659c2a6714ed19d6e90ab4e))
* **release:** prepare for public release ([#1](https://github.com/Fraser-Isbester/tusk/issues/1)) ([5fa5afb](https://github.com/Fraser-Isbester/tusk/commit/5fa5afb3b204c20f24ada12069fdc9ccddfce996))
* **release:** tuskd container image on GHCR, plus --config / TUSK_CONFIG ([#67](https://github.com/Fraser-Isbester/tusk/issues/67)) ([d51748b](https://github.com/Fraser-Isbester/tusk/commit/d51748bd636a2d1b85b7cca39a302f2caf9f8f7a))
* rename Breach→Violation with audit log events, remove roles tab ([1d059ae](https://github.com/Fraser-Isbester/tusk/commit/1d059aeee578b457a8de1d2d4e67c4514030d3ad))
* **rules:** blast-radius limits for automatic actions ([#71](https://github.com/Fraser-Isbester/tusk/issues/71)) ([9436c3c](https://github.com/Fraser-Isbester/tusk/commit/9436c3c37e599bb8a13e00c63df5f7de95f791f9))
* **rules:** starter rule pack, tusk rules validate and init ([#74](https://github.com/Fraser-Isbester/tusk/issues/74)) ([9c357da](https://github.com/Fraser-Isbester/tusk/commit/9c357dab9c28e54a8a3591e2e531b0eaba9a8caa))
* stable query identity, SQL formatting, color cleanup, performance ([0598221](https://github.com/Fraser-Isbester/tusk/commit/0598221fdc0b0b0f4a9233cd34c58b6a1464b200))
* transaction query history ring buffer ([9dbd413](https://github.com/Fraser-Isbester/tusk/commit/9dbd4133545ae7f19493c1ece00801666c252938))
* transaction-scoped identity with xact_start, violations column, cleanup ([e74bb08](https://github.com/Fraser-Isbester/tusk/commit/e74bb08d0c19828c2bea38a1a632cee78db16636))
* **tui:** blocking tree view ([#79](https://github.com/Fraser-Isbester/tusk/issues/79)) ([c83803b](https://github.com/Fraser-Isbester/tusk/commit/c83803b615c377909b6bd8356888bc2ac9cd01a2))
* **tui:** confirm before cancel/terminate; remove bare-PID signals ([#80](https://github.com/Fraser-Isbester/tusk/issues/80)) ([bbb4873](https://github.com/Fraser-Isbester/tusk/commit/bbb48731ab620b394a01edae6fbf78c70ad0040a))
* **tui:** integrated rules editor ([#3](https://github.com/Fraser-Isbester/tusk/issues/3)) ([#10](https://github.com/Fraser-Isbester/tusk/issues/10)) ([7666434](https://github.com/Fraser-Isbester/tusk/commit/76664340dbf8900ae95cf0ff7fa233b61447c0c1))
* **tui:** maintenance view ([#83](https://github.com/Fraser-Isbester/tusk/issues/83)) ([ccbeead](https://github.com/Fraser-Isbester/tusk/commit/ccbeeadda96c52f3e6e7eedd22928c16f6868e82))
* **tui:** pause, configurable refresh interval, profile color, ? help ([#72](https://github.com/Fraser-Isbester/tusk/issues/72)) ([64db20e](https://github.com/Fraser-Isbester/tusk/commit/64db20ee1e2507c848f826bcde1cac1dc35cb118))
* **tui:** register slow-queries, databases and roles views ([#78](https://github.com/Fraser-Isbester/tusk/issues/78)) ([e019a6b](https://github.com/Fraser-Isbester/tusk/commit/e019a6b9684d81855215cfd7f40122ed29f7806c))
* **tui:** replication view ([#82](https://github.com/Fraser-Isbester/tusk/issues/82)) ([6974700](https://github.com/Fraser-Isbester/tusk/commit/6974700e5fe6279f7c8a78b3e388ee6a2e3a8b57))
* **tui:** surface fetch errors and connection health ([#76](https://github.com/Fraser-Isbester/tusk/issues/76)) ([2d37ee6](https://github.com/Fraser-Isbester/tusk/commit/2d37ee6a89c37694d00073f27fd51080317c1264))
* **tuskd:** --audit-required fails closed when the audit log is unwritable ([#81](https://github.com/Fraser-Isbester/tusk/issues/81)) ([2495448](https://github.com/Fraser-Isbester/tusk/commit/2495448335afd4508a3c2273701de86c861d5cd1))
* **tuskd:** add headless rules daemon ([fc9ffce](https://github.com/Fraser-Isbester/tusk/commit/fc9ffceac4a822dc5a83ec7240d54c014c5d06dc)), closes [#5](https://github.com/Fraser-Isbester/tusk/issues/5)
* **tuskd:** Prometheus metrics and health endpoints ([#68](https://github.com/Fraser-Isbester/tusk/issues/68)) ([baee427](https://github.com/Fraser-Isbester/tusk/commit/baee427d789121b475024ca44ef6116244f8b9fe))
* **tuskd:** reload rules and reopen the audit file on SIGHUP ([#66](https://github.com/Fraser-Isbester/tusk/issues/66)) ([13529fd](https://github.com/Fraser-Isbester/tusk/commit/13529fdc4bd2cb2e6567daf9aea77ede0ba00c05))
* **tuskd:** structured JSON-lines audit log and slog logging ([#61](https://github.com/Fraser-Isbester/tusk/issues/61)) ([6ef6c4d](https://github.com/Fraser-Isbester/tusk/commit/6ef6c4d78ffe97fe475a4b96d4856bca7ea5a165))
* **tuskd:** webhook and Slack notifications ([#73](https://github.com/Fraser-Isbester/tusk/issues/73)) ([74fc2a7](https://github.com/Fraser-Isbester/tusk/commit/74fc2a78ea58d2645c37460d1e2e6748fe441664))
* update logo in header to a new style and adjust width ([f19eacc](https://github.com/Fraser-Isbester/tusk/commit/f19eacc696f1a48b745bb59197e9668824d29a0e))


### Bug Fixes

* bump go directive to 1.26.4 to clear stdlib vulnerabilities ([b57b38a](https://github.com/Fraser-Isbester/tusk/commit/b57b38a8f8f36b027d01976ea5d016a2471f4b86))
* completed queries keep duration, history only in txn detail ([1d7f608](https://github.com/Fraser-Isbester/tusk/commit/1d7f6083100ec6c7e735a17c15317c61e16335c2))
* create draft release-please releases for immutable release asset uploads ([ea1d17d](https://github.com/Fraser-Isbester/tusk/commit/ea1d17da75b42765f3adce221102dc56744d37fc))
* queries view shows only active queries ([9d58e86](https://github.com/Fraser-Isbester/tusk/commit/9d58e86e53fe1253e0248ab3eb2053bc8fb42bc9))
* rename QUERIES column to STMTS for consistency ([23510f6](https://github.com/Fraser-Isbester/tusk/commit/23510f64a93116f011e363ac6573e9ae1e44ba49))
* **rules:** key violations and actions on backend identity, not bare PID ([#63](https://github.com/Fraser-Isbester/tusk/issues/63)) ([83402c4](https://github.com/Fraser-Isbester/tusk/commit/83402c4542ca0663c07db74630cdda305da015ed))
* statement count from query text, not history buffer ([7f72492](https://github.com/Fraser-Isbester/tusk/commit/7f724929ba7db264b6406e5105d44727c0e020bc))
* statement counts always show, tags in detail header ([d8cbbb4](https://github.com/Fraser-Isbester/tusk/commit/d8cbbb4c9d24adb7f9ff1fa48f72dc8114e827e4))
* TX shows query count, query shows statement count ([2d5b1a1](https://github.com/Fraser-Isbester/tusk/commit/2d5b1a18bf0c55f2314019b92038b19b296c0780))
* use GoReleaser v2 env syntax for Homebrew tap token ([caea942](https://github.com/Fraser-Isbester/tusk/commit/caea942ff88ee49b4c9f2e5b052eb2a8869a476f))

## [0.2.2](https://github.com/Fraser-Isbester/tusk/compare/v0.2.1...v0.2.2) (2026-12-19)


### Bug Fixes

* create draft release-please releases for immutable release asset uploads ([ea1d17d](https://github.com/Fraser-Isbester/tusk/commit/ea1d17da75b42765f3adce221102dc56744d37fc))

## [0.2.1](https://github.com/Fraser-Isbester/tusk/compare/v0.2.0...v0.2.1) (2026-12-19)


### Bug Fixes

* use GoReleaser v2 env syntax for Homebrew tap token ([caea942](https://github.com/Fraser-Isbester/tusk/commit/caea942ff88ee49b4c9f2e5b052eb2a8869a476f))
