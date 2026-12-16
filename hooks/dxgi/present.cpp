// Cooperative DXGI producer. A busy or absent viewer never stalls Present.
#include "present.h"
#include <d3d11_1.h>
#include <d3d11on12.h>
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

struct UrdpPresent {
    ComPtr<ID3D11Device> device;
    ComPtr<ID3D11DeviceContext> context;
    ComPtr<ID3D11On12Device> bridge;
    ComPtr<ID3D11Texture2D> shared;
    ComPtr<IDXGIKeyedMutex> mutex;
    ComPtr<IDXGISwapChain3> flip;
    HANDLE handle = nullptr;
    HRESULT status = E_FAIL;
    ~UrdpPresent() {
        if (handle)
            CloseHandle(handle);
    }
    HRESULT init(IDXGISwapChain *swap, ID3D12CommandQueue *queue) {
        DXGI_SWAP_CHAIN_DESC desc{};
        CHECK(swap->GetDesc(&desc));
        if (!desc.OutputWindow || desc.SampleDesc.Count != 1 ||
            desc.Flags & (DXGI_SWAP_CHAIN_FLAG_RESTRICTED_CONTENT | DXGI_SWAP_CHAIN_FLAG_HW_PROTECTED |
                          DXGI_SWAP_CHAIN_FLAG_DISPLAY_ONLY))
            return DXGI_ERROR_UNSUPPORTED;
        ComPtr<ID3D11Device> owner;
        D3D11_TEXTURE2D_DESC td{};
        if (queue) {
            CHECK(swap->QueryInterface(IID_PPV_ARGS(&flip)));
            ComPtr<ID3D12Device> gpu;
            CHECK(queue->GetDevice(IID_PPV_ARGS(&gpu)));
            IUnknown *queues[] = {queue};
            CHECK(D3D11On12CreateDevice(gpu.Get(), D3D11_CREATE_DEVICE_BGRA_SUPPORT, nullptr, 0, queues,
                                        1, 0, &device, &context, nullptr));
            CHECK(device.As(&bridge));
            // Create the keyed resource on native D3D11, then open on 11on12.
            ComPtr<IDXGIFactory4> factory;
            ComPtr<IDXGIAdapter> adapter;
            CHECK(CreateDXGIFactory1(IID_PPV_ARGS(&factory)));
            CHECK(factory->EnumAdapterByLuid(gpu->GetAdapterLuid(), IID_PPV_ARGS(&adapter)));
            CHECK(D3D11CreateDevice(adapter.Get(), D3D_DRIVER_TYPE_UNKNOWN, nullptr,
                                    D3D11_CREATE_DEVICE_BGRA_SUPPORT, nullptr, 0, D3D11_SDK_VERSION,
                                    &owner, nullptr, nullptr));
            ComPtr<ID3D12Resource> back;
            CHECK(swap->GetBuffer(0, IID_PPV_ARGS(&back)));
            auto bd = back->GetDesc();
            td.Width = (UINT)bd.Width;
            td.Height = bd.Height;
            td.Format = bd.Format;
        } else {
            CHECK(swap->GetDevice(IID_PPV_ARGS(&device)));
            device->GetImmediateContext(&context);
            owner = device;
            ComPtr<ID3D11Texture2D> back;
            CHECK(swap->GetBuffer(0, IID_PPV_ARGS(&back)));
            back->GetDesc(&td);
        }
        if (td.Format == DXGI_FORMAT_R8G8B8A8_UNORM_SRGB)
            td.Format = DXGI_FORMAT_R8G8B8A8_UNORM;
        if (td.Format == DXGI_FORMAT_B8G8R8A8_UNORM_SRGB)
            td.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
        if (td.Format != DXGI_FORMAT_B8G8R8A8_UNORM && td.Format != DXGI_FORMAT_R8G8B8A8_UNORM)
            return DXGI_ERROR_UNSUPPORTED;
        td.MipLevels = td.ArraySize = 1;
        td.SampleDesc = {1, 0};
        td.Usage = D3D11_USAGE_DEFAULT;
        td.BindFlags = D3D11_BIND_SHADER_RESOURCE | D3D11_BIND_RENDER_TARGET;
        td.CPUAccessFlags = 0;
        td.MiscFlags = D3D11_RESOURCE_MISC_SHARED_NTHANDLE | D3D11_RESOURCE_MISC_SHARED_KEYEDMUTEX;
        ComPtr<ID3D11Texture2D> texture;
        CHECK(owner->CreateTexture2D(&td, nullptr, &texture));
        ComPtr<IDXGIResource1> res;
        CHECK(texture.As(&res));
        wchar_t name[96];
        swprintf(name, 96, L"Local\\urdp-frame-%lu-%llu", GetCurrentProcessId(),
                 (unsigned long long)(uintptr_t)desc.OutputWindow);
        CHECK(res->CreateSharedHandle(nullptr, DXGI_SHARED_RESOURCE_READ | DXGI_SHARED_RESOURCE_WRITE,
                                      name, &handle));
        if (bridge) {
            ComPtr<ID3D11Device1> dev;
            CHECK(device.As(&dev));
            CHECK(dev->OpenSharedResource1(handle, IID_PPV_ARGS(&shared)));
        } else
            shared = texture;
        return shared.As(&mutex);
    }
    HRESULT copy(IDXGISwapChain *swap) {
        HRESULT r = mutex->AcquireSync(0, 0);
        if (r != S_OK)
            return r == WAIT_TIMEOUT ? S_FALSE : E_FAIL;
        ComPtr<ID3D11Resource> src;
        if (bridge) {
            ComPtr<ID3D12Resource> back;
            r = swap->GetBuffer(flip->GetCurrentBackBufferIndex(), IID_PPV_ARGS(&back));
            D3D11_RESOURCE_FLAGS flags{};
            if (SUCCEEDED(r))
                r = bridge->CreateWrappedResource(back.Get(), &flags, D3D12_RESOURCE_STATE_PRESENT,
                                                  D3D12_RESOURCE_STATE_PRESENT, IID_PPV_ARGS(&src));
        } else
            r = swap->GetBuffer(0, IID_PPV_ARGS(&src));
        if (FAILED(r)) {
            mutex->ReleaseSync(0);
            return r;
        }
        ID3D11Resource *resource = src.Get();
        if (bridge)
            bridge->AcquireWrappedResources(&resource, 1);
        context->CopyResource(shared.Get(), resource);
        if (bridge)
            bridge->ReleaseWrappedResources(&resource, 1);
        src.Reset();
        context->Flush();
        return mutex->ReleaseSync(1);
    }
};
extern "C" HRESULT urdpBeforePresent(UrdpPresent **state, IDXGISwapChain *swap,
                                     ID3D12CommandQueue *queue, UINT flags) {
    if (!state || !swap)
        return E_INVALIDARG;
    if (flags & DXGI_PRESENT_TEST)
        return S_FALSE;
    if (!*state) {
        *state = new (std::nothrow) UrdpPresent;
        if (!*state)
            return E_OUTOFMEMORY;
        (*state)->status = (*state)->init(swap, queue);
    }
    return FAILED((*state)->status) ? (*state)->status : (*state)->copy(swap);
}
extern "C" void urdpResetPresent(UrdpPresent **state) {
    if (state) {
        delete *state;
        *state = nullptr;
    }
}
