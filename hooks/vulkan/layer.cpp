// Opt-in Linux Vulkan layer. Each window has its own socket and one consumer,
// with a few buffers so that frames still on the GPU don't hold up the next.
#define VK_USE_PLATFORM_XCB_KHR
#define VK_USE_PLATFORM_XLIB_KHR
#include <vulkan/vk_layer.h>
#include <vulkan/vulkan.h>
#include <unistd.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <sys/stat.h>
#include <ctime>
#include <cerrno>
#include <thread>
#include <condition_variable>
#include <deque>
#include <mutex>
#include <atomic>
#include <unordered_map>
#include <vector>
#include <algorithm>
#include <cstdio>
#include <cstring>
#include <cstdlib>
#include <memory>
#include <string>

namespace {
using Lock = std::lock_guard<std::recursive_mutex>;
std::recursive_mutex mu;
template <class T> void *key(T obj) { return *reinterpret_cast<void **>(obj); }
struct Instance {
    VkInstance instance;
    PFN_vkGetInstanceProcAddr get;
    template <class T> T fn(const char *name) const { return reinterpret_cast<T>(get(instance, name)); }
};
std::unordered_map<void *, Instance> instances;
std::unordered_map<VkSurfaceKHR, uint32_t> windows;
struct Device {
    VkDevice device;
    VkPhysicalDevice physical;
    PFN_vkGetPhysicalDeviceSurfaceCapabilitiesKHR surfaceCaps;
    PFN_vkGetDeviceProcAddr get;
    PFN_vkSetDeviceLoaderData loader;
    VkPhysicalDeviceMemoryProperties mem;
    std::unordered_map<VkQueue, uint32_t> queues;
    template <class T> T fn(const char *name) const { return reinterpret_cast<T>(get(device, name)); }
};
std::unordered_map<void *, Device> devices;
#define FN(name) d.fn<PFN_vk##name>("vk" #name)
#define IFN(name) i.fn<PFN_vk##name>("vk" #name)
struct Packet {
    uint32_t magic, window, w, h, format, slot;
    uint64_t bytes, submitted, ready;
};
static_assert(sizeof(Packet) == 48);
uint64_t now() {
    timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return ts.tv_sec * 1000000000ULL + ts.tv_nsec;
}
// The socket of a window: $URDP_VK_DIR, or urdp-vk in the user's runtime
// directory, then the X display and window that name it for the host.
std::string socketPath(uint32_t window) {
    std::string dir;
    if (auto e = getenv("URDP_VK_DIR"); e && *e == '/')
        dir = e;
    else if (auto r = getenv("XDG_RUNTIME_DIR"); r && *r == '/')
        dir = std::string(r) + "/urdp-vk";
    auto e = getenv("DISPLAY");
    if (dir.empty() || !e)
        return {};
    mkdir(dir.c_str(), 0700);
    std::string display = e;
    if (auto dot = display.find('.', display.rfind(':') + 1); dot != std::string::npos)
        display.resize(dot); // the screen number
    std::replace(display.begin(), display.end(), '/', '_');
    char id[16];
    snprintf(id, sizeof id, "-%x", window);
    return dir + "/" + display + id;
}
// Binds the path, taking it over from a process that died without unlinking it.
bool bindSocket(int fd, const sockaddr_un &addr) {
    if (!bind(fd, (const sockaddr *)&addr, sizeof addr))
        return true;
    if (errno != EADDRINUSE)
        return false;
    int probe = socket(AF_UNIX, SOCK_SEQPACKET | SOCK_NONBLOCK | SOCK_CLOEXEC, 0);
    bool stale = connect(probe, (const sockaddr *)&addr, sizeof addr) && errno == ECONNREFUSED;
    close(probe);
    return stale && !unlink(addr.sun_path) && !bind(fd, (const sockaddr *)&addr, sizeof addr);
}
struct Stream {
    Device &d;
    VkDevice dev;
    Packet msg{};
    int listener = -1, client = -1;
    sockaddr_un addr{};
    // A frame is copied to a free slot, and the slot is free again when the
    // copy is done and the consumer has returned it.
    struct Slot {
        VkBuffer buffer{};
        VkDeviceMemory memory{};
        VkCommandBuffer cmd{};
        VkFence fence{};
        int fd = -1;
        bool used = false;
        uint64_t connection = 0, submitted = 0;
    } slots[4];
    VkCommandPool pool{};
    VkQueue queue{};
    std::vector<VkImage> images;
    std::vector<VkSemaphore> done;
    std::thread worker;
    std::mutex mutex; // guards client, connection, pending, quit and Slot::used
    std::condition_variable cv;
    std::deque<uint32_t> pending;
    uint32_t waiting = ~0u; // the slot whose copy the worker waits for
    uint64_t connection = 0;
    bool quit = false, failed = false;
    explicit Stream(Device &dev) : d(dev), dev(dev.device) {}
    bool open(const std::string &path, uint32_t win, const VkSwapchainCreateInfoKHR &c,
              VkSwapchainKHR sc) {
        if (!win || path.empty() || path.size() >= sizeof addr.sun_path || !d.loader ||
            !FN(GetMemoryFdKHR))
            return false;
        switch (c.imageFormat) {
        case VK_FORMAT_B8G8R8A8_SRGB:
        case VK_FORMAT_B8G8R8A8_UNORM:
        case VK_FORMAT_R8G8B8A8_SRGB:
        case VK_FORMAT_R8G8B8A8_UNORM:
            break;
        default:
            fprintf(stderr, "urdp-vk: unsupported format %u\n", c.imageFormat);
            return false;
        }
        uint32_t count = 0;
        if (FN(GetSwapchainImagesKHR)(dev, sc, &count, nullptr) || !count)
            return false;
        images.resize(count);
        done.resize(count);
        if (FN(GetSwapchainImagesKHR)(dev, sc, &count, images.data()))
            return false;
        addr.sun_family = AF_UNIX;
        strcpy(addr.sun_path, path.c_str());
        listener = socket(AF_UNIX, SOCK_SEQPACKET | SOCK_NONBLOCK | SOCK_CLOEXEC, 0);
        if (listener < 0 || !bindSocket(listener, addr)) {
            fprintf(stderr, "urdp-vk: %s: %s\n", addr.sun_path, strerror(errno));
            addr.sun_path[0] = 0;
            return false;
        }
        if (chmod(addr.sun_path, 0660) || listen(listener, 1))
            return false;
        msg = {0x55564432, win, c.imageExtent.width, c.imageExtent.height, c.imageFormat};
        fprintf(stderr, "urdp-vk: listening for window %#x %ux%u format %u\n", win, msg.w, msg.h,
                msg.format);
        return true;
    }
    bool init(VkQueue q, uint32_t family) {
        queue = q;
        VkCommandPoolCreateInfo pi{VK_STRUCTURE_TYPE_COMMAND_POOL_CREATE_INFO, nullptr,
                                   VK_COMMAND_POOL_CREATE_RESET_COMMAND_BUFFER_BIT, family};
        if (FN(CreateCommandPool)(dev, &pi, nullptr, &pool))
            return false;
        for (auto &slot : slots)
            if (!init(slot))
                return false;
        VkSemaphoreCreateInfo si{VK_STRUCTURE_TYPE_SEMAPHORE_CREATE_INFO};
        for (auto &sem : done)
            if (FN(CreateSemaphore)(dev, &si, nullptr, &sem))
                return false;
        worker = std::thread([this] { run(); });
        return true;
    }
    bool init(Slot &slot) {
        const auto type = VK_EXTERNAL_MEMORY_HANDLE_TYPE_OPAQUE_FD_BIT;
        VkExternalMemoryBufferCreateInfo ext{VK_STRUCTURE_TYPE_EXTERNAL_MEMORY_BUFFER_CREATE_INFO,
                                             nullptr, type};
        VkBufferCreateInfo b{VK_STRUCTURE_TYPE_BUFFER_CREATE_INFO,
                             &ext,
                             0,
                             4ull * msg.w * msg.h,
                             VK_BUFFER_USAGE_TRANSFER_DST_BIT | VK_BUFFER_USAGE_STORAGE_BUFFER_BIT,
                             VK_SHARING_MODE_EXCLUSIVE};
        if (FN(CreateBuffer)(dev, &b, nullptr, &slot.buffer))
            return false;
        VkMemoryRequirements req;
        FN(GetBufferMemoryRequirements)(dev, slot.buffer, &req);
        uint32_t idx = 0;
        for (; idx < d.mem.memoryTypeCount; idx++)
            if ((req.memoryTypeBits & (1u << idx)) &&
                (d.mem.memoryTypes[idx].propertyFlags & VK_MEMORY_PROPERTY_DEVICE_LOCAL_BIT))
                break;
        if (idx == d.mem.memoryTypeCount)
            return false;
        VkMemoryDedicatedAllocateInfo dedicated{
            VK_STRUCTURE_TYPE_MEMORY_DEDICATED_ALLOCATE_INFO, nullptr, {}, slot.buffer};
        VkExportMemoryAllocateInfo exportInfo{VK_STRUCTURE_TYPE_EXPORT_MEMORY_ALLOCATE_INFO, &dedicated,
                                              type};
        VkMemoryAllocateInfo alloc{VK_STRUCTURE_TYPE_MEMORY_ALLOCATE_INFO, &exportInfo, req.size, idx};
        if (FN(AllocateMemory)(dev, &alloc, nullptr, &slot.memory) ||
            FN(BindBufferMemory)(dev, slot.buffer, slot.memory, 0))
            return false;
        msg.bytes = req.size;
        VkMemoryGetFdInfoKHR fi{VK_STRUCTURE_TYPE_MEMORY_GET_FD_INFO_KHR, nullptr, slot.memory, type};
        if (FN(GetMemoryFdKHR)(dev, &fi, &slot.fd))
            return false;
        VkCommandBufferAllocateInfo ci{VK_STRUCTURE_TYPE_COMMAND_BUFFER_ALLOCATE_INFO, nullptr, pool,
                                       VK_COMMAND_BUFFER_LEVEL_PRIMARY, 1};
        if (FN(AllocateCommandBuffers)(dev, &ci, &slot.cmd) || d.loader(dev, slot.cmd))
            return false;
        VkFenceCreateInfo fc{VK_STRUCTURE_TYPE_FENCE_CREATE_INFO};
        return !FN(CreateFence)(dev, &fc, nullptr, &slot.fence);
    }
    void run() {
        std::unique_lock<std::mutex> lock(mutex);
        for (;;) {
            cv.wait(lock, [&] { return !pending.empty() || quit; });
            if (pending.empty())
                return;
            uint32_t n = pending.front();
            auto &slot = slots[n];
            pending.pop_front();
            waiting = n;
            lock.unlock();
            bool ready = FN(WaitForFences)(dev, 1, &slot.fence, VK_TRUE, UINT64_MAX) == VK_SUCCESS;
            uint64_t at = now();
            lock.lock();
            waiting = ~0u;
            slot.used = ready && slot.connection == connection && client >= 0 && send(n, at);
        }
    }
    bool send(uint32_t n, uint64_t ready) {
        Packet out = msg;
        out.slot = n;
        out.submitted = slots[n].submitted;
        out.ready = ready;
        iovec io{&out, sizeof out};
        msghdr m{};
        m.msg_iov = &io;
        m.msg_iovlen = 1;
        alignas(cmsghdr) char ctrl[CMSG_SPACE(sizeof(int))]{};
        m.msg_control = ctrl;
        m.msg_controllen = sizeof ctrl;
        auto c = CMSG_FIRSTHDR(&m);
        c->cmsg_len = CMSG_LEN(sizeof(int));
        c->cmsg_level = SOL_SOCKET;
        c->cmsg_type = SCM_RIGHTS;
        memcpy(CMSG_DATA(c), &slots[n].fd, sizeof(int));
        return sendmsg(client, &m, MSG_NOSIGNAL | MSG_DONTWAIT) == sizeof out;
    }
    // Takes back the slots the consumer returned. False if it is gone.
    bool returned() {
        for (;;) {
            uint8_t n;
            auto got = recv(client, &n, 1, MSG_DONTWAIT);
            if (got < 0 && errno == EINTR)
                continue;
            if (got < 0 && errno == EAGAIN)
                return true;
            if (got != 1 || n >= std::size(slots))
                break;
            slots[n].used = false;
        }
        close(client);
        client = -1;
        // Copies still on the GPU are freed by the worker.
        for (uint32_t n = 0; n < std::size(slots); n++)
            if (std::find(pending.begin(), pending.end(), n) == pending.end() && n != waiting)
                slots[n].used = false;
        return false;
    }
    VkSemaphore capture(VkQueue q, const VkPresentInfoKHR &p) {
        if (failed || !d.queues.count(q))
            return {};
        std::unique_lock<std::mutex> lock(mutex);
        if (client < 0) {
            client = accept4(listener, nullptr, nullptr, SOCK_NONBLOCK | SOCK_CLOEXEC);
            if (client < 0)
                return {};
            connection++;
            if (!queue && !init(q, d.queues.at(q))) {
                fprintf(stderr, "urdp-vk: export initialization failed\n");
                failed = true;
                return {};
            }
        }
        if (q != queue || !returned())
            return {};
        auto free = std::find_if(std::begin(slots), std::end(slots), [](Slot &s) { return !s.used; });
        if (free == std::end(slots))
            return {};
        auto &slot = *free;
        lock.unlock(); // the worker doesn't touch an unused slot
        auto cmd = slot.cmd;
        auto index = p.pImageIndices[0];
        if (index >= images.size())
            return {};
        VkCommandBufferBeginInfo begin{VK_STRUCTURE_TYPE_COMMAND_BUFFER_BEGIN_INFO, nullptr,
                                       VK_COMMAND_BUFFER_USAGE_ONE_TIME_SUBMIT_BIT};
        if (FN(ResetFences)(dev, 1, &slot.fence) || FN(BeginCommandBuffer)(cmd, &begin))
            return {};
        VkImageMemoryBarrier barrier{VK_STRUCTURE_TYPE_IMAGE_MEMORY_BARRIER,
                                     nullptr,
                                     0,
                                     VK_ACCESS_TRANSFER_READ_BIT,
                                     VK_IMAGE_LAYOUT_PRESENT_SRC_KHR,
                                     VK_IMAGE_LAYOUT_TRANSFER_SRC_OPTIMAL,
                                     VK_QUEUE_FAMILY_IGNORED,
                                     VK_QUEUE_FAMILY_IGNORED,
                                     images[index],
                                     {VK_IMAGE_ASPECT_COLOR_BIT, 0, 1, 0, 1}};
        // Each image has its own present semaphore, safe to reuse when
        // the swapchain gives that image back.
        auto pipe = FN(CmdPipelineBarrier);
        // Without a semaphore to wait for, order after the queue's own work.
        VkPipelineStageFlags before = VK_PIPELINE_STAGE_TRANSFER_BIT;
        if (!p.waitSemaphoreCount) {
            before = VK_PIPELINE_STAGE_ALL_COMMANDS_BIT;
            barrier.srcAccessMask = VK_ACCESS_MEMORY_WRITE_BIT;
        }
        pipe(cmd, before, VK_PIPELINE_STAGE_TRANSFER_BIT, 0, 0, nullptr, 0,
             nullptr, 1, &barrier);
        VkBufferImageCopy copy{0, 0, 0, {VK_IMAGE_ASPECT_COLOR_BIT, 0, 0, 1}, {}, {msg.w, msg.h, 1}};
        FN(CmdCopyImageToBuffer)(cmd, images[index], VK_IMAGE_LAYOUT_TRANSFER_SRC_OPTIMAL, slot.buffer,
                                 1, &copy);
        std::swap(barrier.oldLayout, barrier.newLayout);
        barrier.srcAccessMask = VK_ACCESS_TRANSFER_READ_BIT;
        barrier.dstAccessMask = 0;
        VkBufferMemoryBarrier release{VK_STRUCTURE_TYPE_BUFFER_MEMORY_BARRIER,
                                      nullptr,
                                      VK_ACCESS_TRANSFER_WRITE_BIT,
                                      VK_ACCESS_MEMORY_READ_BIT,
                                      VK_QUEUE_FAMILY_IGNORED,
                                      VK_QUEUE_FAMILY_IGNORED,
                                      slot.buffer,
                                      0,
                                      VK_WHOLE_SIZE};
        pipe(cmd, VK_PIPELINE_STAGE_TRANSFER_BIT, VK_PIPELINE_STAGE_ALL_COMMANDS_BIT, 0, 0, nullptr, 1,
             &release, 1, &barrier);
        if (FN(EndCommandBuffer)(cmd))
            return {};
        std::vector<VkPipelineStageFlags> stages(p.waitSemaphoreCount, VK_PIPELINE_STAGE_TRANSFER_BIT);
        VkSubmitInfo submit{VK_STRUCTURE_TYPE_SUBMIT_INFO,
                            nullptr,
                            p.waitSemaphoreCount,
                            p.pWaitSemaphores,
                            stages.data(),
                            1,
                            &cmd,
                            1,
                            &done[index]};
        slot.submitted = now();
        if (FN(QueueSubmit)(q, 1, &submit, slot.fence))
            return {};
        {
            std::lock_guard<std::mutex> lock(mutex);
            slot.used = true;
            slot.connection = connection;
            pending.push_back(&slot - slots);
        }
        cv.notify_one();
        return done[index];
    }
    ~Stream() {
        if (worker.joinable()) {
            {
                std::lock_guard<std::mutex> lock(mutex);
                quit = true;
            }
            cv.notify_one();
            worker.join();
            FN(DeviceWaitIdle)(dev);
        }
        for (auto sem : done)
            if (sem)
                FN(DestroySemaphore)(dev, sem, nullptr);
        for (auto &slot : slots) {
            if (slot.fence)
                FN(DestroyFence)(dev, slot.fence, nullptr);
            if (slot.buffer)
                FN(DestroyBuffer)(dev, slot.buffer, nullptr);
            if (slot.memory)
                FN(FreeMemory)(dev, slot.memory, nullptr);
            if (slot.fd >= 0)
                close(slot.fd);
        }
        if (pool)
            FN(DestroyCommandPool)(dev, pool, nullptr);
        if (client >= 0)
            close(client);
        if (listener >= 0) {
            close(listener);
            if (*addr.sun_path)
                unlink(addr.sun_path);
        }
    }
};
std::unordered_map<VkSwapchainKHR, std::unique_ptr<Stream>> streams;
template <class T> T *link(const void *p, VkStructureType type, VkLayerFunction f) {
    for (auto n = (T *)p; n; n = (T *)n->pNext)
        if (n->sType == type && n->function == f)
            return n;
    return nullptr;
}
VkResult createInstance(const VkInstanceCreateInfo *c, const VkAllocationCallbacks *a,
                        VkInstance *out) {
    auto data = link<VkLayerInstanceCreateInfo>(c->pNext, VK_STRUCTURE_TYPE_LOADER_INSTANCE_CREATE_INFO,
                                                VK_LAYER_LINK_INFO);
    if (!data)
        return VK_ERROR_INITIALIZATION_FAILED;
    auto next = data->u.pLayerInfo;
    data->u.pLayerInfo = next->pNext;
    Instance i{{}, next->pfnNextGetInstanceProcAddr};
    auto r = IFN(CreateInstance)(c, a, out);
    if (!r) {
        Lock lock(mu);
        instances[key(*out)] = {*out, i.get};
    }
    return r;
}
void destroyInstance(VkInstance inst, const VkAllocationCallbacks *a) {
    Lock lock(mu);
    auto i = instances.at(key(inst));
    instances.erase(key(inst));
    IFN(DestroyInstance)(inst, a);
}
VkResult createDevice(VkPhysicalDevice phys, const VkDeviceCreateInfo *c,
                      const VkAllocationCallbacks *a, VkDevice *out) {
    Lock lock(mu);
    auto i = instances.at(key(phys));
    auto data = link<VkLayerDeviceCreateInfo>(c->pNext, VK_STRUCTURE_TYPE_LOADER_DEVICE_CREATE_INFO,
                                              VK_LAYER_LINK_INFO);
    auto cb = link<VkLayerDeviceCreateInfo>(c->pNext, VK_STRUCTURE_TYPE_LOADER_DEVICE_CREATE_INFO,
                                            VK_LOADER_DATA_CALLBACK);
    if (!data)
        return VK_ERROR_INITIALIZATION_FAILED;
    auto next = data->u.pLayerInfo;
    data->u.pLayerInfo = next->pNext;
    auto create = (PFN_vkCreateDevice)next->pfnNextGetInstanceProcAddr(i.instance, "vkCreateDevice");
    VkDeviceCreateInfo copy = *c;
    std::vector<const char *> exts;
    for (uint32_t j = 0; j < c->enabledExtensionCount; j++)
        exts.push_back(c->ppEnabledExtensionNames[j]);
    const char *ext = VK_KHR_EXTERNAL_MEMORY_FD_EXTENSION_NAME;
    uint32_t count = 0;
    auto enumerate = IFN(EnumerateDeviceExtensionProperties);
    enumerate(phys, nullptr, &count, nullptr);
    std::vector<VkExtensionProperties> available(count);
    if (!enumerate(phys, nullptr, &count, available.data()) &&
        std::any_of(available.begin(), available.end(),
                    [&](auto &p) { return !strcmp(p.extensionName, ext); }) &&
        std::none_of(exts.begin(), exts.end(), [&](auto name) { return !strcmp(name, ext); })) {
        exts.push_back(ext);
        copy.enabledExtensionCount = exts.size();
        copy.ppEnabledExtensionNames = exts.data();
    }
    auto r = create(phys, &copy, a, out);
    if (r)
        return r;
    auto &d = devices[key(*out)];
    d.device = *out;
    d.physical = phys;
    d.surfaceCaps = IFN(GetPhysicalDeviceSurfaceCapabilitiesKHR);
    d.get = next->pfnNextGetDeviceProcAddr;
    d.loader = cb ? cb->u.pfnSetDeviceLoaderData : nullptr;
    IFN(GetPhysicalDeviceMemoryProperties)(phys, &d.mem);
    IFN(GetPhysicalDeviceQueueFamilyProperties)(phys, &count, nullptr);
    std::vector<VkQueueFamilyProperties> families(count);
    IFN(GetPhysicalDeviceQueueFamilyProperties)(phys, &count, families.data());
    for (uint32_t j = 0; j < c->queueCreateInfoCount; j++) {
        auto &f = c->pQueueCreateInfos[j];
        if (f.flags || !(families[f.queueFamilyIndex].queueFlags & VK_QUEUE_GRAPHICS_BIT))
            continue;
        for (uint32_t n = 0; n < f.queueCount; n++) {
            VkQueue q;
            FN(GetDeviceQueue)(*out, f.queueFamilyIndex, n, &q);
            d.queues[q] = f.queueFamilyIndex;
        }
    }
    return r;
}
void destroyDevice(VkDevice dev, const VkAllocationCallbacks *a) {
    Lock lock(mu);
    auto &d = devices.at(key(dev));
    auto destroy = FN(DestroyDevice);
    devices.erase(key(dev));
    destroy(dev, a);
}
#define SURFACE(kind)                                                                                  \
    VkResult create##kind(VkInstance inst, const Vk##kind##SurfaceCreateInfoKHR *c,                    \
                          const VkAllocationCallbacks *a, VkSurfaceKHR *out) {                         \
        Lock lock(mu);                                                                                 \
        auto i = instances.at(key(inst));                                                              \
        auto r = IFN(Create##kind##SurfaceKHR)(inst, c, a, out);                                       \
        if (!r)                                                                                        \
            windows[*out] = c->window;                                                                 \
        return r;                                                                                      \
    }
SURFACE(Xcb)
SURFACE(Xlib)
void destroySurface(VkInstance inst, VkSurfaceKHR surface, const VkAllocationCallbacks *a) {
    Lock lock(mu);
    auto i = instances.at(key(inst));
    windows.erase(surface);
    IFN(DestroySurfaceKHR)(inst, surface, a);
}
VkResult createSwap(VkDevice dev, const VkSwapchainCreateInfoKHR *c, const VkAllocationCallbacks *a,
                    VkSwapchainKHR *out) {
    Lock lock(mu);
    auto &d = devices.at(key(dev));
    auto copy = *c;
    bool capture = windows.count(c->surface) && c->imageArrayLayers == 1 &&
                   !(c->flags & VK_SWAPCHAIN_CREATE_PROTECTED_BIT_KHR);
    // A failed creation can retire oldSwapchain. Check transfer support up
    // front so that the original call is always forwarded exactly once.
    if (capture && !(copy.imageUsage & VK_IMAGE_USAGE_TRANSFER_SRC_BIT)) {
        VkSurfaceCapabilitiesKHR caps{};
        capture = d.surfaceCaps && d.surfaceCaps(d.physical, c->surface, &caps) == VK_SUCCESS &&
                  (caps.supportedUsageFlags & VK_IMAGE_USAGE_TRANSFER_SRC_BIT);
        if (capture)
            copy.imageUsage |= VK_IMAGE_USAGE_TRANSFER_SRC_BIT;
    }
    auto r = FN(CreateSwapchainKHR)(dev, &copy, a, out);
    if (!r && capture) {
        streams.erase(c->oldSwapchain);
        auto s = std::make_unique<Stream>(d);
        if (s->open(socketPath(windows.at(c->surface)), windows.at(c->surface), *c, *out))
            streams[*out] = std::move(s);
    }
    return r;
}
void destroySwap(VkDevice dev, VkSwapchainKHR sc, const VkAllocationCallbacks *a) {
    Lock lock(mu);
    auto &d = devices.at(key(dev));
    streams.erase(sc);
    FN(DestroySwapchainKHR)(dev, sc, a);
}
VkResult present(VkQueue q, const VkPresentInfoKHR *p) {
    std::unique_lock lock(mu);
    auto &d = devices.at(key(q));
    auto fn = FN(QueuePresentKHR);
    VkPresentInfoKHR copy = *p;
    VkSemaphore sem{};
    if (p->swapchainCount == 1) {
        auto s = streams.find(*p->pSwapchains);
        if (s != streams.end())
            sem = s->second->capture(q, *p);
    }
    if (sem) {
        copy.waitSemaphoreCount = 1;
        copy.pWaitSemaphores = &sem;
    }
    lock.unlock();
    return fn(q, &copy);
}
#define HOOK(vk, fn)                                                                                   \
    if (!strcmp(name, #vk))                                                                            \
    return reinterpret_cast<PFN_vkVoidFunction>(fn)
PFN_vkVoidFunction intercept(const char *name) {
    HOOK(vkCreateSwapchainKHR, createSwap);
    HOOK(vkDestroySwapchainKHR, destroySwap);
    HOOK(vkQueuePresentKHR, present);
    HOOK(vkDestroyDevice, destroyDevice);
    return nullptr;
}
PFN_vkVoidFunction gdpa(VkDevice dev, const char *name) {
    HOOK(vkGetDeviceProcAddr, gdpa);
    Lock lock(mu);
    auto &d = devices.at(key(dev));
    auto fn = d.get(dev, name);
    if (fn)
        if (auto h = intercept(name))
            return h;
    return fn;
}
PFN_vkVoidFunction gipa(VkInstance inst, const char *name) {
    HOOK(vkGetInstanceProcAddr, gipa);
    HOOK(vkGetDeviceProcAddr, gdpa);
    HOOK(vkCreateInstance, createInstance);
    if (!inst)
        return nullptr;
    Lock lock(mu);
    auto i = instances.at(key(inst));
    auto fn = i.get(inst, name);
    if (!fn)
        return nullptr;
    HOOK(vkDestroyInstance, destroyInstance);
    HOOK(vkCreateDevice, createDevice);
    HOOK(vkCreateXcbSurfaceKHR, createXcb);
    HOOK(vkCreateXlibSurfaceKHR, createXlib);
    HOOK(vkDestroySurfaceKHR, destroySurface);
    if (auto h = intercept(name))
        return h;
    return fn;
}
} // namespace
extern "C" __attribute__((visibility("default"))) VkResult
vkNegotiateLoaderLayerInterfaceVersion(VkNegotiateLayerInterface *v) {
    v->loaderLayerInterfaceVersion = std::min(v->loaderLayerInterfaceVersion, 2u);
    v->pfnGetInstanceProcAddr = gipa;
    v->pfnGetDeviceProcAddr = gdpa;
    v->pfnGetPhysicalDeviceProcAddr = nullptr;
    return VK_SUCCESS;
}
