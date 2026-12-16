// Optional adapter for the public ReShade add-on API.
#include "present.h"
#include <reshade.hpp>
namespace {
using namespace reshade;
constexpr uint8_t guid[16] = {0x32, 0xe3, 0x78, 0x50, 0x98, 0x4e, 0x43, 0xd2,
                              0xad, 0x47, 0x60, 0xe4, 0x39, 0x7c, 0xa6, 0x42};
void before(api::command_queue *queue, api::swapchain *chain, const api::rect *, const api::rect *,
            uint32_t, const api::rect *) {
    auto backend = chain->get_device()->get_api();
    if (backend != api::device_api::d3d11 && backend != api::device_api::d3d12)
        return;
    if (!queue && backend == api::device_api::d3d12)
        return;
    auto swap = reinterpret_cast<IDXGISwapChain *>(chain->get_native());
    auto q = backend == api::device_api::d3d12
                 ? reinterpret_cast<ID3D12CommandQueue *>(queue->get_native())
                 : nullptr;
    auto state = chain->get_private_data<UrdpPresent>(guid);
    auto previous = state;
    urdpBeforePresent(&state, swap, q, 0);
    if (state != previous)
        chain->set_private_data(guid, reinterpret_cast<uint64_t>(state));
}
void destroy(api::swapchain *chain, bool) {
    auto state = chain->get_private_data<UrdpPresent>(guid);
    if (!state)
        return;
    chain->set_private_data(guid, 0);
    urdpResetPresent(&state);
}
} // namespace
BOOL WINAPI DllMain(HMODULE module, DWORD reason, LPVOID) {
    if (reason == DLL_PROCESS_ATTACH) {
        if (!reshade::register_addon(module))
            return FALSE;
        reshade::register_event<reshade::addon_event::present>(before);
        reshade::register_event<reshade::addon_event::destroy_swapchain>(destroy);
    } else if (reason == DLL_PROCESS_DETACH) {
        reshade::unregister_addon(module);
    }
    return TRUE;
}
