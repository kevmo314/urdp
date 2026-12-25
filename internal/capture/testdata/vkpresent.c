// vkpresent WINDOWS WIDTH HEIGHT [LOAD]: present a solid color to each window at about
// 60 fps, red to the first and blue to the second. The second waits for its
// rendering itself and presents without a semaphore. Prints each window's id.
//
// With LOAD, fill 256 MB that many times a frame, keep two frames in flight, and
// print the frame rate to stderr. That keeps the GPU busy, as a game does.
#define VK_USE_PLATFORM_XCB_KHR
#include <stdio.h>
#include <stdlib.h>
#include <time.h>
#include <vulkan/vulkan.h>
#include <xcb/xcb.h>

#define CK(x)                                       \
	do {                                            \
		VkResult r_ = (x);                          \
		if (r_ < 0) {                               \
			fprintf(stderr, "%s: %d\n", #x, r_);    \
			exit(1);                                \
		}                                           \
	} while (0)

typedef struct {
	xcb_window_t window;
	VkSurfaceKHR surface;
	VkSwapchainKHR chain;
	VkImage images[16];
	VkSemaphore done[16];
	uint32_t count;
} Target;

static VkPhysicalDevice gpu;
static VkDevice dev;
static const VkFormat format = VK_FORMAT_B8G8R8A8_UNORM;

static void create_chain(Target *t) {
	VkSurfaceCapabilitiesKHR caps;
	CK(vkGetPhysicalDeviceSurfaceCapabilitiesKHR(gpu, t->surface, &caps));
	VkSwapchainKHR old = t->chain;
	vkDeviceWaitIdle(dev);
	VkSwapchainCreateInfoKHR ci = {
		.sType = VK_STRUCTURE_TYPE_SWAPCHAIN_CREATE_INFO_KHR,
		.surface = t->surface,
		.minImageCount = caps.minImageCount + 1,
		.imageFormat = format,
		.imageExtent = caps.currentExtent,
		.imageArrayLayers = 1,
		.imageUsage = VK_IMAGE_USAGE_TRANSFER_DST_BIT,
		.preTransform = caps.currentTransform,
		.compositeAlpha = VK_COMPOSITE_ALPHA_OPAQUE_BIT_KHR,
		.presentMode = VK_PRESENT_MODE_FIFO_KHR,
		.oldSwapchain = old,
	};
	CK(vkCreateSwapchainKHR(dev, &ci, NULL, &t->chain));
	if (old) vkDestroySwapchainKHR(dev, old, NULL);
	t->count = 16;
	CK(vkGetSwapchainImagesKHR(dev, t->chain, &t->count, t->images));
}

static void barrier(VkCommandBuffer cmd, VkImage image, VkImageLayout from, VkImageLayout to) {
	VkImageMemoryBarrier b = {
		.sType = VK_STRUCTURE_TYPE_IMAGE_MEMORY_BARRIER,
		.srcAccessMask = VK_ACCESS_TRANSFER_WRITE_BIT,
		.dstAccessMask = VK_ACCESS_TRANSFER_WRITE_BIT,
		.oldLayout = from,
		.newLayout = to,
		.srcQueueFamilyIndex = VK_QUEUE_FAMILY_IGNORED,
		.dstQueueFamilyIndex = VK_QUEUE_FAMILY_IGNORED,
		.image = image,
		.subresourceRange = {VK_IMAGE_ASPECT_COLOR_BIT, 0, 1, 0, 1},
	};
	vkCmdPipelineBarrier(cmd, VK_PIPELINE_STAGE_TRANSFER_BIT, VK_PIPELINE_STAGE_TRANSFER_BIT, 0, 0,
						 NULL, 0, NULL, 1, &b);
}

int main(int argc, char **argv) {
	int windows = argc > 1 ? atoi(argv[1]) : 1;
	int w = argc > 2 ? atoi(argv[2]) : 640, h = argc > 3 ? atoi(argv[3]) : 480;
	int load = argc > 4 ? atoi(argv[4]) : 0;
	if (windows < 1 || windows > 2 || (load && windows > 1)) return 1;
	xcb_connection_t *c = xcb_connect(NULL, NULL);
	if (xcb_connection_has_error(c)) return 2;
	xcb_screen_t *screen = xcb_setup_roots_iterator(xcb_get_setup(c)).data;

	const char *ie[] = {"VK_KHR_surface", "VK_KHR_xcb_surface"};
	VkApplicationInfo app = {.sType = VK_STRUCTURE_TYPE_APPLICATION_INFO,
							 .apiVersion = VK_API_VERSION_1_1};
	VkInstanceCreateInfo ici = {.sType = VK_STRUCTURE_TYPE_INSTANCE_CREATE_INFO,
								.pApplicationInfo = &app,
								.enabledExtensionCount = 2,
								.ppEnabledExtensionNames = ie};
	VkInstance inst;
	CK(vkCreateInstance(&ici, NULL, &inst));
	Target targets[2] = {0};
	for (int i = 0; i < windows; i++) {
		Target *t = &targets[i];
		t->window = xcb_generate_id(c);
		xcb_create_window(c, XCB_COPY_FROM_PARENT, t->window, screen->root, 0, 0, w, h, 0,
						  XCB_WINDOW_CLASS_INPUT_OUTPUT, screen->root_visual, 0, NULL);
		xcb_map_window(c, t->window);
		xcb_flush(c);
		VkXcbSurfaceCreateInfoKHR si = {.sType = VK_STRUCTURE_TYPE_XCB_SURFACE_CREATE_INFO_KHR,
										.connection = c,
										.window = t->window};
		CK(vkCreateXcbSurfaceKHR(inst, &si, NULL, &t->surface));
	}

	uint32_t n = 1, families = 16, family = 0;
	if (vkEnumeratePhysicalDevices(inst, &n, &gpu) < 0 || !n) return 2;
	VkQueueFamilyProperties fp[16];
	vkGetPhysicalDeviceQueueFamilyProperties(gpu, &families, fp);
	while (family < families && !(fp[family].queueFlags & VK_QUEUE_GRAPHICS_BIT)) family++;
	for (int i = 0; i < windows; i++) {
		VkBool32 ok = 0;
		vkGetPhysicalDeviceSurfaceSupportKHR(gpu, family, targets[i].surface, &ok);
		if (!ok) return 2;
	}
	float priority = 1;
	VkDeviceQueueCreateInfo qi = {.sType = VK_STRUCTURE_TYPE_DEVICE_QUEUE_CREATE_INFO,
								  .queueFamilyIndex = family,
								  .queueCount = 1,
								  .pQueuePriorities = &priority};
	const char *de[] = {"VK_KHR_swapchain"};
	VkDeviceCreateInfo dci = {.sType = VK_STRUCTURE_TYPE_DEVICE_CREATE_INFO,
							  .queueCreateInfoCount = 1,
							  .pQueueCreateInfos = &qi,
							  .enabledExtensionCount = 1,
							  .ppEnabledExtensionNames = de};
	CK(vkCreateDevice(gpu, &dci, NULL, &dev));
	VkQueue queue;
	vkGetDeviceQueue(dev, family, 0, &queue);
	VkSemaphoreCreateInfo sci = {.sType = VK_STRUCTURE_TYPE_SEMAPHORE_CREATE_INFO};
	for (int i = 0; i < windows; i++) {
		create_chain(&targets[i]);
		for (int j = 0; j < 16; j++) CK(vkCreateSemaphore(dev, &sci, NULL, &targets[i].done[j]));
	}
	for (int i = 0; i < windows; i++) printf("%x\n", targets[i].window);
	fflush(stdout);

	VkCommandPoolCreateInfo pi = {.sType = VK_STRUCTURE_TYPE_COMMAND_POOL_CREATE_INFO,
								  .flags = VK_COMMAND_POOL_CREATE_RESET_COMMAND_BUFFER_BIT,
								  .queueFamilyIndex = family};
	VkCommandPool pool;
	CK(vkCreateCommandPool(dev, &pi, NULL, &pool));
	VkCommandBufferAllocateInfo ai = {.sType = VK_STRUCTURE_TYPE_COMMAND_BUFFER_ALLOCATE_INFO,
									  .commandPool = pool,
									  .level = VK_COMMAND_BUFFER_LEVEL_PRIMARY,
									  .commandBufferCount = 2};
	VkCommandBuffer cmds[2];
	CK(vkAllocateCommandBuffers(dev, &ai, cmds));
	VkFenceCreateInfo fi = {.sType = VK_STRUCTURE_TYPE_FENCE_CREATE_INFO};
	VkFence acquired, fences[2];
	CK(vkCreateFence(dev, &fi, NULL, &acquired));
	fi.flags = VK_FENCE_CREATE_SIGNALED_BIT;
	for (int i = 0; i < 2; i++) CK(vkCreateFence(dev, &fi, NULL, &fences[i]));
	VkBuffer work = VK_NULL_HANDLE;
	if (load) {
		VkBufferCreateInfo bi = {.sType = VK_STRUCTURE_TYPE_BUFFER_CREATE_INFO,
								 .size = 256 << 20,
								 .usage = VK_BUFFER_USAGE_TRANSFER_DST_BIT};
		CK(vkCreateBuffer(dev, &bi, NULL, &work));
		VkMemoryRequirements req;
		vkGetBufferMemoryRequirements(dev, work, &req);
		VkPhysicalDeviceMemoryProperties mp;
		vkGetPhysicalDeviceMemoryProperties(gpu, &mp);
		uint32_t type = 0;
		while (!(req.memoryTypeBits & (1u << type)) ||
			   !(mp.memoryTypes[type].propertyFlags & VK_MEMORY_PROPERTY_DEVICE_LOCAL_BIT))
			type++;
		VkMemoryAllocateInfo mi = {.sType = VK_STRUCTURE_TYPE_MEMORY_ALLOCATE_INFO,
								   .allocationSize = req.size,
								   .memoryTypeIndex = type};
		VkDeviceMemory memory;
		CK(vkAllocateMemory(dev, &mi, NULL, &memory));
		CK(vkBindBufferMemory(dev, work, memory, 0));
	}
	struct timespec start, now;
	clock_gettime(CLOCK_MONOTONIC, &start);
	for (unsigned frame = 0;; frame++) {
		if (load && frame && frame % 100 == 0) {
			clock_gettime(CLOCK_MONOTONIC, &now);
			fprintf(stderr, "%.1f fps\n",
					100 / (now.tv_sec - start.tv_sec + (now.tv_nsec - start.tv_nsec) / 1e9));
			start = now;
		}
		VkCommandBuffer cmd = cmds[frame % 2];
		VkFence fence = fences[frame % 2];
		for (int i = 0; i < windows; i++) {
			Target *t = &targets[i];
			uint32_t index;
			VkResult r = vkAcquireNextImageKHR(dev, t->chain, UINT64_MAX, VK_NULL_HANDLE, acquired, &index);
			if (r == VK_ERROR_OUT_OF_DATE_KHR) {
				create_chain(t);
				continue;
			}
			CK(r);
			CK(vkWaitForFences(dev, 1, &acquired, VK_TRUE, UINT64_MAX));
			CK(vkResetFences(dev, 1, &acquired));
			CK(vkWaitForFences(dev, 1, &fence, VK_TRUE, UINT64_MAX));
			CK(vkResetFences(dev, 1, &fence));
			VkCommandBufferBeginInfo bi = {.sType = VK_STRUCTURE_TYPE_COMMAND_BUFFER_BEGIN_INFO,
										   .flags = VK_COMMAND_BUFFER_USAGE_ONE_TIME_SUBMIT_BIT};
			CK(vkBeginCommandBuffer(cmd, &bi));
			barrier(cmd, t->images[index], VK_IMAGE_LAYOUT_UNDEFINED,
					VK_IMAGE_LAYOUT_TRANSFER_DST_OPTIMAL);
			VkClearColorValue color = {{!i, 0, i, 1}};
			VkImageSubresourceRange all = {VK_IMAGE_ASPECT_COLOR_BIT, 0, 1, 0, 1};
			vkCmdClearColorImage(cmd, t->images[index], VK_IMAGE_LAYOUT_TRANSFER_DST_OPTIMAL, &color, 1,
								 &all);
			barrier(cmd, t->images[index], VK_IMAGE_LAYOUT_TRANSFER_DST_OPTIMAL,
					VK_IMAGE_LAYOUT_PRESENT_SRC_KHR);
			for (int j = 0; j < load; j++) {
				vkCmdFillBuffer(cmd, work, 0, VK_WHOLE_SIZE, j);
				VkMemoryBarrier mb = {.sType = VK_STRUCTURE_TYPE_MEMORY_BARRIER,
									  .srcAccessMask = VK_ACCESS_TRANSFER_WRITE_BIT,
									  .dstAccessMask = VK_ACCESS_TRANSFER_WRITE_BIT};
				vkCmdPipelineBarrier(cmd, VK_PIPELINE_STAGE_TRANSFER_BIT,
									 VK_PIPELINE_STAGE_TRANSFER_BIT, 0, 1, &mb, 0, NULL, 0, NULL);
			}
			CK(vkEndCommandBuffer(cmd));
			VkSubmitInfo si = {.sType = VK_STRUCTURE_TYPE_SUBMIT_INFO,
							   .commandBufferCount = 1,
							   .pCommandBuffers = &cmd,
							   .signalSemaphoreCount = !i,
							   .pSignalSemaphores = &t->done[index]};
			CK(vkQueueSubmit(queue, 1, &si, fence));
			if (i) CK(vkWaitForFences(dev, 1, &fence, VK_TRUE, UINT64_MAX));
			VkPresentInfoKHR p = {.sType = VK_STRUCTURE_TYPE_PRESENT_INFO_KHR,
								  .waitSemaphoreCount = !i,
								  .pWaitSemaphores = &t->done[index],
								  .swapchainCount = 1,
								  .pSwapchains = &t->chain,
								  .pImageIndices = &index};
			r = vkQueuePresentKHR(queue, &p);
			if (r == VK_ERROR_OUT_OF_DATE_KHR || r == VK_SUBOPTIMAL_KHR)
				create_chain(t);
			else
				CK(r);
		}
		if (!load) nanosleep(&(struct timespec){0, 15000000}, NULL);
	}
}
