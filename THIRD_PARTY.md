# Third-Party Components

`herdr-super` has zero third-party Go modules and zero third-party Python or Node.js packages to install. Browser assets are embedded in the Go binary.

## Adapted Go Code & Browser Integration

- **herdr-tty** (`internal/terminal/`)
  - Upstream: https://github.com/dark2momo/herdr-tty
  - License: MIT (see `third_party/herdr-tty.LICENSE`)

## Runtime Dependencies (Installed Separately)

- **ttyd**: https://github.com/tsl0922/ttyd (MIT; includes xterm.js and its frontend dependencies)
- **Herdr**: https://herdr.dev (persistent terminal sessions and native tabs)

## Embedded Vendored Frontend Assets

- **JetBrains Mono v2.304** (`internal/web/assets/fonts/`)
  - Upstream: https://github.com/JetBrains/JetBrainsMono
  - License: SIL Open Font License 1.1 (see `third_party/JetBrainsMono.OFL.txt`)

- **Mermaid v12.4.1** (`internal/web/assets/vendor/mermaid-12.4.1.min.js`)
  - Source: [npm release tarball](https://registry.npmjs.org/mermaid/-/mermaid-12.4.1.tgz), `package/dist/mermaid.min.js`
  - License: MIT (see `third_party/mermaid.LICENSE`, `third_party/mermaid.NOTICES`, and notices retained in the bundle)
