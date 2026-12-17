#include <windows.h>
#include <objbase.h>
#include <shlwapi.h>

#include <cstdio>
#include <string>
#include <vector>

#include "WebView2.h"

extern "C" {
void *webview_get_native_handle(void *w, int kind);
char *tbResolveLocalAsset(const char *uri);
void tbFreeLocalCString(char *p);
}

namespace {

std::wstring utf8ToWide(const std::string &s) {
  if (s.empty()) {
    return std::wstring();
  }
  int n = MultiByteToWideChar(CP_UTF8, 0, s.data(), (int)s.size(), nullptr, 0);
  if (n <= 0) {
    return std::wstring();
  }
  std::wstring out((size_t)n, L'\0');
  MultiByteToWideChar(CP_UTF8, 0, s.data(), (int)s.size(), &out[0], n);
  return out;
}

std::string wideToUtf8(const wchar_t *s) {
  if (!s || !*s) {
    return std::string();
  }
  int n = WideCharToMultiByte(CP_UTF8, 0, s, -1, nullptr, 0, nullptr, nullptr);
  if (n <= 1) {
    return std::string();
  }
  std::string out((size_t)(n - 1), '\0');
  WideCharToMultiByte(CP_UTF8, 0, s, -1, &out[0], n, nullptr, nullptr);
  return out;
}

std::wstring mimeForPath(const std::wstring &path) {
  size_t dot = path.find_last_of(L'.');
  if (dot == std::wstring::npos) {
    return L"";
  }
  std::wstring ext = path.substr(dot);
  for (auto &ch : ext) {
    if (ch >= L'A' && ch <= L'Z') {
      ch = (wchar_t)(ch - L'A' + L'a');
    }
  }
  if (ext == L".css") return L"text/css; charset=utf-8";
  if (ext == L".js") return L"application/javascript; charset=utf-8";
  if (ext == L".svg") return L"image/svg+xml";
  if (ext == L".webp") return L"image/webp";
  if (ext == L".png") return L"image/png";
  if (ext == L".jpg" || ext == L".jpeg") return L"image/jpeg";
  if (ext == L".gif") return L"image/gif";
  if (ext == L".ico") return L"image/x-icon";
  if (ext == L".woff2") return L"font/woff2";
  if (ext == L".woff") return L"font/woff";
  if (ext == L".json") return L"application/json; charset=utf-8";
  if (ext == L".txt") return L"text/plain; charset=utf-8";
  return L"";
}

class StaticAssetHandler : public ICoreWebView2WebResourceRequestedEventHandler {
 public:
  explicit StaticAssetHandler(ICoreWebView2Environment *env) : env_(env) {
    if (env_) {
      env_->AddRef();
    }
  }

  ~StaticAssetHandler() {
    if (env_) {
      env_->Release();
    }
  }

  HRESULT STDMETHODCALLTYPE QueryInterface(REFIID riid, void **ppv) override {
    if (!ppv) {
      return E_POINTER;
    }
    if (IsEqualIID(riid, IID_IUnknown) ||
        IsEqualIID(riid, IID_ICoreWebView2WebResourceRequestedEventHandler)) {
      *ppv = static_cast<ICoreWebView2WebResourceRequestedEventHandler *>(this);
      AddRef();
      return S_OK;
    }
    *ppv = nullptr;
    return E_NOINTERFACE;
  }

  ULONG STDMETHODCALLTYPE AddRef() override {
    return (ULONG)InterlockedIncrement(&ref_count_);
  }

  ULONG STDMETHODCALLTYPE Release() override {
    LONG count = InterlockedDecrement(&ref_count_);
    if (count == 0) {
      delete this;
    }
    return (ULONG)count;
  }

  HRESULT STDMETHODCALLTYPE Invoke(
      ICoreWebView2 *sender,
      ICoreWebView2WebResourceRequestedEventArgs *args) override {
    (void)sender;
    if (!args || !env_) {
      return S_OK;
    }
    ICoreWebView2WebResourceRequest *request = nullptr;
    if (FAILED(args->get_Request(&request)) || !request) {
      return S_OK;
    }
    LPWSTR uri = nullptr;
    if (FAILED(request->get_Uri(&uri)) || !uri) {
      request->Release();
      return S_OK;
    }
    std::string uri8 = wideToUtf8(uri);
    CoTaskMemFree(uri);

    bool isGet = false;
    LPWSTR method = nullptr;
    if (SUCCEEDED(request->get_Method(&method)) && method) {
      isGet = _wcsicmp(method, L"GET") == 0;
      CoTaskMemFree(method);
    }
    request->Release();
    if (!isGet) {
      return S_OK;
    }

    char *rawPath = tbResolveLocalAsset(uri8.c_str());
    if (!rawPath) {
      return S_OK;
    }
    std::wstring path = utf8ToWide(rawPath);
    tbFreeLocalCString(rawPath);
    std::wstring mime = mimeForPath(path);
    if (path.empty() || mime.empty()) {
      return S_OK;
    }

    FILE *f = _wfopen(path.c_str(), L"rb");
    if (!f) {
      return S_OK;
    }
    if (fseek(f, 0, SEEK_END) != 0) {
      fclose(f);
      return S_OK;
    }
    long size = ftell(f);
    if (size < 0) {
      fclose(f);
      return S_OK;
    }
    rewind(f);
    std::vector<unsigned char> data((size_t)size);
    if (size > 0 && fread(data.data(), 1, data.size(), f) != data.size()) {
      fclose(f);
      return S_OK;
    }
    fclose(f);
    if (data.empty()) {
      return S_OK;
    }

    IStream *stream = SHCreateMemStream(data.data(), (UINT)data.size());
    if (!stream) {
      return S_OK;
    }
    std::wstring headers =
        L"Content-Type: " + mime +
        L"\r\nCache-Control: no-cache"
        L"\r\nX-Content-Type-Options: nosniff"
        L"\r\nContent-Length: " + std::to_wstring(data.size()) + L"\r\n";
    ICoreWebView2WebResourceResponse *response = nullptr;
    HRESULT hr = env_->CreateWebResourceResponse(
        stream, 200, L"OK", headers.c_str(), &response);
    stream->Release();
    if (FAILED(hr) || !response) {
      return S_OK;
    }
    args->put_Response(response);
    response->Release();
    return S_OK;
  }

 private:
  LONG ref_count_ = 1;
  ICoreWebView2Environment *env_ = nullptr;
};

}  // namespace

extern "C" int tbInstallLocalAssetInterceptor(void *webview) {
  if (!webview) {
    return 0;
  }
  auto *controller = static_cast<ICoreWebView2Controller *>(
      webview_get_native_handle(webview, 2 /* BROWSER_CONTROLLER */));
  if (!controller) {
    return 0;
  }
  ICoreWebView2 *core = nullptr;
  if (FAILED(controller->get_CoreWebView2(&core)) || !core) {
    return 0;
  }
  ICoreWebView2_2 *core2 = nullptr;
  if (FAILED(core->QueryInterface(
          IID_ICoreWebView2_2, reinterpret_cast<void **>(&core2))) ||
      !core2) {
    core->Release();
    return 0;
  }
  ICoreWebView2Environment *env = nullptr;
  if (FAILED(core2->get_Environment(&env)) || !env) {
    core2->Release();
    core->Release();
    return 0;
  }
  core2->Release();

  auto *handler = new StaticAssetHandler(env);
  env->Release();

  HRESULT hr = core->AddWebResourceRequestedFilter(
      L"*", COREWEBVIEW2_WEB_RESOURCE_CONTEXT_ALL);
  EventRegistrationToken token;
  if (SUCCEEDED(hr)) {
    hr = core->add_WebResourceRequested(handler, &token);
  }
  core->Release();
  if (FAILED(hr)) {
    handler->Release();
    return 0;
  }
  // 保留一份引用到进程退出，避免事件源对处理器引用计数实现差异导致悬空指针。
  static StaticAssetHandler *kept = nullptr;
  kept = handler;
  (void)kept;
  return 1;
}
