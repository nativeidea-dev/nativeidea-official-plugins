# NativeVim (`nativeidea.vim`)

Official IdeaVim-style modal editing plugin for [NativeIDEA](https://github.com/nativeidea-dev/nativeidea), compiled as an in-process native shared library over NSGo's `nativeext` v1 C-ABI using [`github.com/nativeidea-dev/nativeidea-plugin-sdk`](https://github.com/nativeidea-dev/nativeidea-plugin-sdk).

## Building Locally

```sh
# macOS (arm64/x64)
CGO_ENABLED=1 go build -buildmode=c-shared -tags=nativeext_plugin -o lib/libnativevim.dylib .

# Linux (x64/arm64)
CGO_ENABLED=1 go build -buildmode=c-shared -tags=nativeext_plugin -o lib/libnativevim.so .

# Windows (x64/arm64)
CGO_ENABLED=1 go build -buildmode=c-shared -tags=nativeext_plugin -o lib/nativevim.dll .
```

## Running Tests

```sh
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test -count=1 ./...
```
