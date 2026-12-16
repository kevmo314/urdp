// Consumer for applications that opt into hooks/dxgi/present.cpp.
#include <d3d11_1.h>
#include <d3dcompiler.h>
#include <wrl/client.h>
#include <cstdio>
#include <new>
using Microsoft::WRL::ComPtr;
#define CHECK(expr)                                                                                    \
    do {                                                                                               \
        HRESULT hr_ = (expr);                                                                          \
        if (FAILED(hr_))                                                                               \
            return hr_;                                                                                \
    } while (0)
struct DxReader {
    ComPtr<ID3D11Texture2D> shared, bgra;
    ComPtr<IDXGIKeyedMutex> mutex;
    ComPtr<ID3D11ShaderResourceView> srv;
    ComPtr<ID3D11RenderTargetView> rtv;
    ComPtr<ID3D11VertexShader> vs;
    ComPtr<ID3D11PixelShader> ps;
    D3D11_TEXTURE2D_DESC desc{};
    HRESULT open(ID3D11Device *device, HWND hwnd) {
        DWORD pid = 0;
        if (!GetWindowThreadProcessId(hwnd, &pid))
            return E_FAIL;
        wchar_t name[96];
        swprintf(name, 96, L"Local\\urdp-frame-%lu-%llu", pid, (unsigned long long)(uintptr_t)hwnd);
        ComPtr<ID3D11Device1> dev;
        CHECK(device->QueryInterface(IID_PPV_ARGS(&dev)));
        CHECK(dev->OpenSharedResourceByName(name, DXGI_SHARED_RESOURCE_READ, IID_PPV_ARGS(&shared)));
        CHECK(shared.As(&mutex));
        shared->GetDesc(&desc);
        if (desc.ArraySize != 1 || desc.MipLevels != 1 || desc.SampleDesc.Count != 1)
            return E_FAIL;
        if (desc.Format == DXGI_FORMAT_B8G8R8A8_UNORM)
            return S_OK;
        if (desc.Format != DXGI_FORMAT_R8G8B8A8_UNORM)
            return DXGI_ERROR_UNSUPPORTED;
        // A shader pass converts RGBA swapchains to the encoder's BGRA format.
        CHECK(device->CreateShaderResourceView(shared.Get(), nullptr, &srv));
        auto td = desc;
        td.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
        td.MiscFlags = 0;
        td.BindFlags = D3D11_BIND_RENDER_TARGET;
        CHECK(device->CreateTexture2D(&td, nullptr, &bgra));
        CHECK(device->CreateRenderTargetView(bgra.Get(), nullptr, &rtv));
        const char shader[] = R"(Texture2D<float4> src:register(t0);
 float4 vertex(uint i:SV_VertexID):SV_Position{return float4(i==1?3:-1,i==2?-3:1,0,1);}
 float4 pixel(float4 p:SV_Position):SV_Target{return src.Load(int3(int2(p.xy),0));})";
        ComPtr<ID3DBlob> code;
        CHECK(D3DCompile(shader, sizeof(shader) - 1, nullptr, nullptr, nullptr, "vertex", "vs_4_0", 0,
                         0, &code, nullptr));
        CHECK(
            device->CreateVertexShader(code->GetBufferPointer(), code->GetBufferSize(), nullptr, &vs));
        CHECK(D3DCompile(shader, sizeof(shader) - 1, nullptr, nullptr, nullptr, "pixel", "ps_4_0", 0, 0,
                         &code, nullptr));
        return device->CreatePixelShader(code->GetBufferPointer(), code->GetBufferSize(), nullptr, &ps);
    }
    ID3D11Texture2D *image(ID3D11DeviceContext *ctx) {
        if (!bgra)
            return shared.Get();
        D3D11_VIEWPORT vp{0, 0, (float)desc.Width, (float)desc.Height, 0, 1};
        ctx->RSSetViewports(1, &vp);
        ctx->IASetPrimitiveTopology(D3D11_PRIMITIVE_TOPOLOGY_TRIANGLELIST);
        ctx->VSSetShader(vs.Get(), nullptr, 0);
        ctx->PSSetShader(ps.Get(), nullptr, 0);
        ctx->OMSetRenderTargets(1, rtv.GetAddressOf(), nullptr);
        ctx->PSSetShaderResources(0, 1, srv.GetAddressOf());
        ctx->Draw(3, 0);
        ID3D11ShaderResourceView *empty = nullptr;
        ctx->PSSetShaderResources(0, 1, &empty);
        ctx->OMSetRenderTargets(0, nullptr, nullptr);
        return bgra.Get();
    }
};
extern "C" void dx_reader_close(DxReader *r) { delete r; }
extern "C" void dx_reader_release(DxReader *r) { r->mutex->ReleaseSync(0); }
extern "C" HRESULT dx_reader_acquire(DxReader **slot, ID3D11Device *dev, ID3D11DeviceContext *ctx,
                                     HWND hwnd, UINT timeout, ID3D11Texture2D **frame) {
    if (!*slot) {
        auto r = new (std::nothrow) DxReader;
        if (!r)
            return E_OUTOFMEMORY;
        HRESULT hr = r->open(dev, hwnd);
        if (FAILED(hr)) {
            delete r;
            return hr;
        }
        *slot = r;
    }
    auto r = *slot;
    HRESULT hr = r->mutex->AcquireSync(1, timeout);
    if (hr != S_OK)
        return hr == WAIT_TIMEOUT ? S_FALSE : E_FAIL;
    *frame = r->image(ctx);
    return S_OK;
}
