#pragma once
#include <dxgi1_4.h>
#include <d3d12.h>

// Call on the presentation thread. Supply the swapchain's direct queue
// for D3D12, nullptr for D3D11. Reset before ResizeBuffers or destruction.
struct UrdpPresent;
extern "C" HRESULT urdpBeforePresent(UrdpPresent **state, IDXGISwapChain *swap,
                                     ID3D12CommandQueue *queue, UINT flags);
extern "C" void urdpResetPresent(UrdpPresent **state);
