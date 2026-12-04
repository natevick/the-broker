# Vendored terminal renderer

Copied from the npm tarballs below with one change: the trailing `//# sourceMappingURL=...` comment line is removed from the three `.mjs` files, because no source maps are shipped and a browser would otherwise request a map that does not exist. Nothing else is edited. Nothing here is fetched at run time.

| Package | Version | Tarball sha256 |
|---|---|---|
| @xterm/xterm | 6.0.0 | `908e66e04af6c8dc6b00dd3b54de088e2e81e5ed866284fd6c2fb3c2d1c7a3f6` |
| @xterm/addon-fit | 0.11.0 | `26003b4517a132b64e4ff228fd88a5fda3fff5e606c76093f6dcff772e9ecec0` |
| @xterm/addon-webgl | 0.19.0 | `b51c9ca08dfd1b35e1f1b833334497a9a8412110569b26e03cb6e1ab7341fb61` |

| File | Taken from | Tarball file sha256 | Shipped sha256 | Removed |
|---|---|---|---|---|
| `xterm.mjs` | `package/lib/xterm.mjs` | `b336ec65a086c056d4804b3d4c2347da5663d3f23c3f25be866467bd8857ad59` | `3fd3d0046d2604ea5860235e2f96625a2fab158dcf3d4cfb0f7c1655559a5d9a` | `//# sourceMappingURL=xterm.mjs.map` (last line) |
| `xterm.css` | `package/css/xterm.css` | `854a7c0fb70e8b1a083c16797ab827299fb18744f5ad34f227b48337e33293c6` | `854a7c0fb70e8b1a083c16797ab827299fb18744f5ad34f227b48337e33293c6` | none |
| `LICENSE-xterm` | `package/LICENSE` | `b569f629d00f2626a8100df2a1798210535621e42164dfd426a6fe5aac7b0ccd` | `b569f629d00f2626a8100df2a1798210535621e42164dfd426a6fe5aac7b0ccd` | none |
| `addon-fit.mjs` | `package/lib/addon-fit.mjs` | `2d87e1bddc73be9111de8beee5370c3bb7aac9c94e18e6f245f02ca741ef1769` | `aa22c5f28e4d64118ac0e7d60276b3384188e59dd104c96e43760d6e2cedd771` | `//# sourceMappingURL=addon-fit.mjs.map` (last line) |
| `LICENSE-addon-fit` | `package/LICENSE` | `e256f01188af527e4d06d21d06fbf785ae9c50d4b328bf03cbe0ba7f0aa4228f` | `e256f01188af527e4d06d21d06fbf785ae9c50d4b328bf03cbe0ba7f0aa4228f` | none |
| `addon-webgl.mjs` | `package/lib/addon-webgl.mjs` | `5ac2cbbb8a861ba99176eda0ee91f10c08de32d091e3488edf699ad111131ebb` | `434111ccc15a9a09c5c6073cd43f9c74c9129c2b4384db3ad6057077b9ff9f69` | `//# sourceMappingURL=addon-webgl.mjs.map` (last line) |
| `LICENSE-addon-webgl` | `package/LICENSE` | `21b975c39532001d431dc3b2c29fbff691d83f370833a66b54698bda290fde0e` | `21b975c39532001d431dc3b2c29fbff691d83f370833a66b54698bda290fde0e` | none |

Only these three packages are allowed. The webgl addon is a renderer: it draws the terminal's own program output into a canvas and has no link, clipboard, file or network capability, so the operator approved it to give full 24-bit colour under the strict CSP (the DOM renderer applies 24-bit colour through style attributes, which the CSP blocks). The web-links, clipboard, image, serialize, search and unicode addons are never added: a terminal that can open links or write the clipboard from program output is a way for a hostile process to act on the person watching it.

To update, download the new tarballs, check their sha256 against the npm registry's `dist.integrity`, replace the files above, remove the trailing sourceMappingURL line from the `.mjs` files, and edit this table. `TestVendoredTerminalFilesAreTheTarballFilesMinusTheSourceMapComment` fails until the table matches.
