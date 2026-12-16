#include <initializer_list>
#include "../present.h"
#include <d3d11_1.h>
#include <d3d11on12.h>
#include <wrl/client.h>
#include <cstdio>
using Microsoft::WRL::ComPtr;
struct DxReader;
extern "C" HRESULT dx_reader_acquire(DxReader **, ID3D11Device *, ID3D11DeviceContext *, HWND, UINT,
                                     ID3D11Texture2D **);
extern "C" void dx_reader_release(DxReader *);
extern "C" void dx_reader_close(DxReader *);
#define TEST(call)                                                                                     \
    do {                                                                                               \
        HRESULT hr_ = (call);                                                                          \
        if (hr_ != S_OK) {                                                                             \
            printf("failed line %d hr=%08lx\n", __LINE__, hr_);                                        \
            return false;                                                                              \
        }                                                                                              \
    } while (0)
bool run(HWND win, bool dx12, DXGI_FORMAT format) {
    printf("DX%d format %u ", dx12 ? 12 : 11, format);
    ComPtr<ID3D11Device> dev, receiver;
    ComPtr<ID3D11DeviceContext> ctx, read;
    ComPtr<ID3D12CommandQueue> queue;
    ComPtr<ID3D11On12Device> bridge;
    TEST(D3D11CreateDevice(nullptr, D3D_DRIVER_TYPE_HARDWARE, nullptr, 0, nullptr, 0, D3D11_SDK_VERSION,
                           &receiver, nullptr, &read));
    if (dx12) {
        ComPtr<ID3D12Device> gpu;
        TEST(D3D12CreateDevice(nullptr, D3D_FEATURE_LEVEL_11_0, IID_PPV_ARGS(&gpu)));
        D3D12_COMMAND_QUEUE_DESC q{};
        TEST(gpu->CreateCommandQueue(&q, IID_PPV_ARGS(&queue)));
        IUnknown *qs[] = {queue.Get()};
        TEST(D3D11On12CreateDevice(gpu.Get(), 0, nullptr, 0, qs, 1, 0, &dev, &ctx, nullptr));
        TEST(dev.As(&bridge));
    } else {
        TEST(D3D11CreateDevice(nullptr, D3D_DRIVER_TYPE_HARDWARE, nullptr, 0, nullptr, 0,
                               D3D11_SDK_VERSION, &dev, nullptr, &ctx));
    }
    ComPtr<IDXGIFactory2> factory;
    TEST(CreateDXGIFactory1(IID_PPV_ARGS(&factory)));
    DXGI_SWAP_CHAIN_DESC1 d{};
    d.Width = 320;
    d.Height = 180;
    d.SampleDesc.Count = 1;
    d.BufferCount = 2;
    d.Format = format;
    d.SwapEffect = DXGI_SWAP_EFFECT_FLIP_DISCARD;
    d.BufferUsage = DXGI_USAGE_RENDER_TARGET_OUTPUT;
    ComPtr<IDXGISwapChain1> chain;
    TEST(factory->CreateSwapChainForHwnd(dx12 ? (IUnknown *)queue.Get() : (IUnknown *)dev.Get(), win,
                                         &d, nullptr, nullptr, &chain));
    ComPtr<IDXGISwapChain3> flip;
    TEST(chain.As(&flip));
    struct State {
        UrdpPresent *hook = nullptr;
        DxReader *reader = nullptr;
        ~State() {
            dx_reader_close(reader);
            urdpResetPresent(&hook);
        }
    } state;
    for (int i = 0; i < 4; i++) {
        ComPtr<ID3D11Resource> back;
        if (dx12) {
            ComPtr<ID3D12Resource> raw;
            TEST(chain->GetBuffer(flip->GetCurrentBackBufferIndex(), IID_PPV_ARGS(&raw)));
            D3D11_RESOURCE_FLAGS flags{D3D11_BIND_RENDER_TARGET};
            TEST(bridge->CreateWrappedResource(raw.Get(), &flags, D3D12_RESOURCE_STATE_PRESENT,
                                               D3D12_RESOURCE_STATE_PRESENT, IID_PPV_ARGS(&back)));
            bridge->AcquireWrappedResources(back.GetAddressOf(), 1);
        } else {
            TEST(chain->GetBuffer(0, IID_PPV_ARGS(&back)));
        }
        ComPtr<ID3D11RenderTargetView> target;
        TEST(dev->CreateRenderTargetView(back.Get(), nullptr, &target));
        float color[4] = {float(i & 1), 1, float(1 - (i & 1)), 1};
        ctx->ClearRenderTargetView(target.Get(), color);
        if (dx12) {
            bridge->ReleaseWrappedResources(back.GetAddressOf(), 1);
            ctx->Flush();
        }
        TEST(urdpBeforePresent(&state.hook, chain.Get(), queue.Get(), 0));
        ID3D11Texture2D *image = nullptr;
        TEST(dx_reader_acquire(&state.reader, receiver.Get(), read.Get(), win, 500, &image));
        D3D11_TEXTURE2D_DESC td;
        image->GetDesc(&td);
        td.BindFlags = 0;
        td.MiscFlags = 0;
        td.CPUAccessFlags = D3D11_CPU_ACCESS_READ;
        td.Usage = D3D11_USAGE_STAGING;
        ComPtr<ID3D11Texture2D> stage;
        TEST(receiver->CreateTexture2D(&td, nullptr, &stage));
        read->CopyResource(stage.Get(), image);
        D3D11_MAPPED_SUBRESOURCE map;
        TEST(read->Map(stage.Get(), 0, D3D11_MAP_READ, 0, &map));
        auto pixel = *(unsigned *)map.pData;
        read->Unmap(stage.Get(), 0);
        dx_reader_release(state.reader);
        if (pixel != (i & 1 ? 0xffffff00u : 0xff00ffffu)) {
            printf("wrong pixel %08x\n", pixel);
            return false;
        }
        TEST(chain->Present(0, 0));
    }
    puts("PASS");
    return true;
}
int main() {
    setvbuf(stdout, nullptr, _IONBF, 0);
    int failed = 0;
    for (int dx : {11, 12})
        for (auto format : {DXGI_FORMAT_B8G8R8A8_UNORM, DXGI_FORMAT_R8G8B8A8_UNORM}) {
            HWND win = CreateWindowW(L"STATIC", L"URDP DXGI test", WS_OVERLAPPEDWINDOW, 0, 0, 340, 240,
                                     nullptr, nullptr, GetModuleHandle(nullptr), nullptr);
            if (!run(win, dx == 12, format))
                failed++;
            DestroyWindow(win);
        }
    return failed;
}
