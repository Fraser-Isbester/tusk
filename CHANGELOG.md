# Changelog

## [0.3.0](https://github.com/Fraser-Isbester/tusk/compare/v0.2.2...v0.3.0) (2026-12-25)


### Features

* adopt workspace FSM, TableView/filters, skins/plugins, agent drawer, and PTY goldens ([#106](https://github.com/Fraser-Isbester/tusk/issues/106)) ([a609240](https://github.com/Fraser-Isbester/tusk/commit/a609240a6b2e280d870ccba6db271eba0beaedb7))
* **tui:** add 30fps animated elephant/tusk splash screen with live reveal ([69d2be6](https://github.com/Fraser-Isbester/tusk/commit/69d2be6b97a86327a60c34d8d7b19d4ee5acd971))
* **tui:** add elephant/tusk splash screen and compact 3-line header ([7ada9a3](https://github.com/Fraser-Isbester/tusk/commit/7ada9a336365b8f1af495494817d439521793de1))
* **tui:** add elephant/tusk splash screen, compact 3-line header, and drop retired Go Report badge ([c89382c](https://github.com/Fraser-Isbester/tusk/commit/c89382c3a01679c9c8a3c189fbdee994f6caa930))
* **tui:** add scry-style compact/collapsible header with meters and graceful narrowing ([1389f0f](https://github.com/Fraser-Isbester/tusk/commit/1389f0f67a337a00f983f188c0e4da9bce064b3d))
* **tui:** wire scry-style collapsible header and animated splash overlay into App ([f052b04](https://github.com/Fraser-Isbester/tusk/commit/f052b040bd1c0131ab09dfe3021ee9e609176c61))


### Bug Fixes

* **config:** accept skin, aliases, hotkeys and plugins keys ([#123](https://github.com/Fraser-Isbester/tusk/issues/123)) ([e3c5160](https://github.com/Fraser-Isbester/tusk/commit/e3c5160b3d8402538e39c163832341173107365c))
* **rules:** check the guards before the gate on manual actions ([#124](https://github.com/Fraser-Isbester/tusk/issues/124)) ([8ce8074](https://github.com/Fraser-Isbester/tusk/commit/8ce8074deb62fe5949441889b6e189cba6480f0f))
* **rules:** gate every action except log, not just cancel and terminate ([#93](https://github.com/Fraser-Isbester/tusk/issues/93)) ([67c8b5e](https://github.com/Fraser-Isbester/tusk/commit/67c8b5e1ede7fb5bc1b382e9a214a5d9819c14d9))
* **tui:** ignore movement keys on a list with nothing to select ([#121](https://github.com/Fraser-Isbester/tusk/issues/121)) ([d2416a5](https://github.com/Fraser-Isbester/tusk/commit/d2416a5508bcd2fe702d284bdd78a48282b0f12d))
* **tui:** quit on the first Ctrl-C while the splash is showing ([bdce361](https://github.com/Fraser-Isbester/tusk/commit/bdce3619020e275c8997c5d0bbb7ab4894f7e2e6))
* **tui:** repaint header on navigation, honor splash duration, cut long header lines ([9ffc208](https://github.com/Fraser-Isbester/tusk/commit/9ffc20899dccc558a1b1c51a1008cffacb9a628d))
* **tui:** restore 8-line header and enable splash screen in --demo mode ([fcb368e](https://github.com/Fraser-Isbester/tusk/commit/fcb368e2cc70e5ebefcb241ceccbd5e84eeefb81))
* **tui:** show n, not a, as the rules view's add key ([#122](https://github.com/Fraser-Isbester/tusk/issues/122)) ([6a11119](https://github.com/Fraser-Isbester/tusk/commit/6a111192fe4006976217ca4fd33b78c744d8fcdf))
* **tuskd:** apply protect: and action caps on SIGHUP reload ([#94](https://github.com/Fraser-Isbester/tusk/issues/94)) ([3da95af](https://github.com/Fraser-Isbester/tusk/commit/3da95afd30e0237163ec0acd57463c24d9b51b1b))

## [0.2.2](https://github.com/Fraser-Isbester/tusk/compare/v0.2.1...v0.2.2) (2026-12-19)


### Bug Fixes

* create draft release-please releases for immutable release asset uploads ([ea1d17d](https://github.com/Fraser-Isbester/tusk/commit/ea1d17da75b42765f3adce221102dc56744d37fc))

## [0.2.1](https://github.com/Fraser-Isbester/tusk/compare/v0.2.0...v0.2.1) (2026-12-19)


### Bug Fixes

* use GoReleaser v2 env syntax for Homebrew tap token ([caea942](https://github.com/Fraser-Isbester/tusk/commit/caea942ff88ee49b4c9f2e5b052eb2a8869a476f))
