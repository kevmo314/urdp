#define GL_GLEXT_PROTOTYPES
#include <dlfcn.h>
#include <string.h>
#include <GL/glx.h>
#include <ffnvcodec/dynlink_loader.h>
#include <libavcodec/avcodec.h>
#include <libavutil/hwcontext_cuda.h>

#include "gl_linux.h"
#include "vkgl_linux.h"

typedef struct {
	vkgl vk[4]; // capture.VulkanSlots
	GLuint program;
	Display *d;
	GLXPixmap view;
	GLXPbuffer surface;
	GLXContext gl;
	PFNGLXBINDTEXIMAGEEXTPROC bind;
	PFNGLXRELEASETEXIMAGEEXTPROC release;
	CudaFunctions *cu;
	CUcontext ctx;
	CUgraphicsResource resource;
} nvgl;

static void destroy_gl(nvgl *g) {
	if (g->resource && !g->cu->cuCtxPushCurrent(g->ctx)) {
		CUcontext prev;
		g->cu->cuGraphicsUnregisterResource(g->resource);
		g->cu->cuCtxPopCurrent(&prev);
	}
	cuda_free_functions(&g->cu);
	if (g->gl) glXDestroyContext(g->d, g->gl);
	if (g->surface) glXDestroyPbuffer(g->d, g->surface);
	if (g->view) glXDestroyPixmap(g->d, g->view);
	if (g->d) XCloseDisplay(g->d);
	free(g);
}

static void free_frames(AVHWFramesContext *fc) { destroy_gl(fc->user_opaque); }

static int create_gl(nvgl *g, Pixmap pix) {
	Display *d = g->d = XOpenDisplay(NULL);
	if (!d || DefaultDepth(d, DefaultScreen(d)) != 24) return -1;
	const char *ext = glXQueryExtensionsString(d, DefaultScreen(d));
	if (!ext || !strstr(ext, "GLX_EXT_texture_from_pixmap")) return -1;
	int attrs[] = {GLX_DRAWABLE_TYPE,
				   GLX_PIXMAP_BIT | GLX_PBUFFER_BIT,
				   GLX_BIND_TO_TEXTURE_RGB_EXT,
				   True,
				   GLX_RENDER_TYPE,
				   GLX_RGBA_BIT,
				   GLX_RED_SIZE,
				   8,
				   GLX_GREEN_SIZE,
				   8,
				   GLX_BLUE_SIZE,
				   8,
				   None};
	int n;
	GLXFBConfig *configs = glXChooseFBConfig(d, DefaultScreen(d), attrs, &n);
	if (!configs) return -1;
	GLXFBConfig config = NULL;
	for (int i = 0; i < n; i++) {
		XVisualInfo *v = glXGetVisualFromFBConfig(d, configs[i]);
		int targets = 0;
		glXGetFBConfigAttrib(d, configs[i], GLX_BIND_TO_TEXTURE_TARGETS_EXT, &targets);
		if (v && v->depth == 24 && (targets & GLX_TEXTURE_2D_BIT_EXT)) config = configs[i];
		if (v) XFree(v);
		if (config) break;
	}
	XFree(configs);
	if (!config) return -1;
	g->gl = glXCreateNewContext(d, config, GLX_RGBA_TYPE, NULL, True);
	if (!g->gl || !glXIsDirect(d, g->gl)) return -1;
	int pa[] = {GLX_PBUFFER_WIDTH, 1, GLX_PBUFFER_HEIGHT, 1, None};
	g->surface = glXCreatePbuffer(d, config, pa);
	int a[] = {GLX_TEXTURE_TARGET_EXT, GLX_TEXTURE_2D_EXT, GLX_TEXTURE_FORMAT_EXT,
			   GLX_TEXTURE_FORMAT_RGB_EXT, None};
	g->view = glXCreatePixmap(d, config, pix, a);
	g->bind = (PFNGLXBINDTEXIMAGEEXTPROC)glXGetProcAddress((const GLubyte *)"glXBindTexImageEXT");
	g->release = (PFNGLXRELEASETEXIMAGEEXTPROC)glXGetProcAddress((const GLubyte *)"glXReleaseTexImageEXT");
	return g->view && g->surface && g->bind && g->release ? 0 : -1;
}

// The input is a GLX texture-from-pixmap. The output is one R8UI (NV12) or
// R16UI (P010) texture containing Y followed by UV, registered read-only with the CUDA driver.
static int init_shader(nvgl *g, int w, int h, int ten, const char *shader) {
	GLint linked = 0;
	GLuint program = glCreateShaderProgramv(GL_COMPUTE_SHADER, 1, &shader);
	glGetProgramiv(program, GL_LINK_STATUS, &linked);
	if (!linked) {
		char log[1024] = {0};
		glGetProgramInfoLog(program, sizeof(log), NULL, log);
		fprintf(stderr, "nvgl shader: %s\n", log);
		return -1;
	}
	g->program = program;
	glUseProgram(program);
	unsigned int inverted = 0;
	glXQueryDrawable(g->d, g->view, GLX_Y_INVERTED_EXT, &inverted);
	glUniform1i(glGetUniformLocation(program, "flip"), inverted);
	glUniform1i(glGetUniformLocation(program, "ten"), ten);
	GLenum format = ten ? GL_R16UI : GL_R8UI;
	GLuint tex[2];
	glGenTextures(2, tex);
	glBindTexture(GL_TEXTURE_2D, tex[1]);
	glTexStorage2D(GL_TEXTURE_2D, 1, format, w, h + h / 2);
	glBindImageTexture(0, tex[1], 0, GL_FALSE, 0, GL_WRITE_ONLY, format);
	glBindTexture(GL_TEXTURE_2D, tex[0]);
	glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MIN_FILTER, GL_NEAREST);
	glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MAG_FILTER, GL_NEAREST);
	// Some X servers reject a texture binding asynchronously. Check the
	// actual bound image dimensions before switching off CPU capture.
	g->bind(g->d, g->view, GLX_FRONT_LEFT_EXT, NULL);
	GLint width = 0, height = 0;
	glGetTexLevelParameteriv(GL_TEXTURE_2D, 0, GL_TEXTURE_WIDTH, &width);
	glGetTexLevelParameteriv(GL_TEXTURE_2D, 0, GL_TEXTURE_HEIGHT, &height);
	g->release(g->d, g->view, GLX_FRONT_LEFT_EXT);
	if (width != w || height != h) return -1;
	if (glGetError() != GL_NO_ERROR || g->cu->cuCtxPushCurrent(g->ctx)) return -1;
	CUcontext prev;
	int r = g->cu->cuGraphicsGLRegisterImage(&g->resource, tex[1], GL_TEXTURE_2D,
											 CU_GRAPHICS_REGISTER_FLAGS_READ_ONLY);
	g->cu->cuCtxPopCurrent(&prev);
	return r;
}

// Attach GL resources to the frames context: its free callback runs
// before FFmpeg releases the CUDA device, including on open failure.
static int setup_gl(AVCodecContext *c, Pixmap pix, const char *shader) {
	nvgl *g = calloc(1, sizeof(*g));
	if (!g) return -1;
	int r = -1, ten = c->pix_fmt == AV_PIX_FMT_P010LE;
	AVBufferRef *device = NULL;
	if (gl_load() || cuda_load_functions(&g->cu, NULL) || g->cu->cuInit(0) || create_gl(g, pix)) goto fail;
	if (!glXMakeCurrent(g->d, g->surface, g->gl)) goto fail;
	GLint major = 0, minor = 0;
	glGetIntegerv(GL_MAJOR_VERSION, &major);
	glGetIntegerv(GL_MINOR_VERSION, &minor);
	if (major < 4 || (major == 4 && minor < 3)) goto done;
	unsigned int count = 0;
	CUdevice id;
	r = -2;
	if (g->cu->cuGLGetDevices(&count, &id, 1, CU_GL_DEVICE_LIST_ALL) || count != 1) goto done;
	char name[32];
	snprintf(name, sizeof(name), "%d", id);
	r = -3;
	if (av_hwdevice_ctx_create(&device, AV_HWDEVICE_TYPE_CUDA, name, NULL, 0) < 0) goto done;
	AVHWDeviceContext *dc = (AVHWDeviceContext *)device->data;
	g->ctx = ((AVCUDADeviceContext *)dc->hwctx)->cuda_ctx;
	r = -4;
	if (init_shader(g, c->width, c->height, ten, shader)) goto done;
	r = -5;
	c->hw_frames_ctx = av_hwframe_ctx_alloc(device);
	if (!c->hw_frames_ctx) goto done;
	AVHWFramesContext *fc = (AVHWFramesContext *)c->hw_frames_ctx->data;
	fc->format = c->pix_fmt = AV_PIX_FMT_CUDA;
	fc->sw_format = c->sw_pix_fmt = ten ? AV_PIX_FMT_P010LE : AV_PIX_FMT_NV12;
	fc->width = c->width;
	fc->height = c->height;
	fc->user_opaque = g;
	fc->free = free_frames;
	r = av_hwframe_ctx_init(c->hw_frames_ctx);
done:
	glXMakeCurrent(g->d, None, NULL);
fail:
	if (!c->hw_frames_ctx) destroy_gl(g);
	av_buffer_unref(&device);
	return r;
}

// Map the shader output into CUDA and copy each plane device-to-device
// into FFmpeg-owned pitched storage. No host pixels are involved.
static int copy_cuda(nvgl *g, AVFrame *f, int ten) {
	CudaFunctions *cu = g->cu;
	int r = cu->cuGraphicsMapResources(1, &g->resource, NULL);
	if (r) return r;
	CUDA_MEMCPY2D cp = {0};
	cp.srcMemoryType = CU_MEMORYTYPE_ARRAY;
	cp.dstMemoryType = CU_MEMORYTYPE_DEVICE;
	cp.WidthInBytes = f->width << ten;
	r = cu->cuGraphicsSubResourceGetMappedArray(&cp.srcArray, g->resource, 0, 0);
	for (int i = 0; !r && i < 2; i++) {
		cp.srcY = i * f->height;
		cp.Height = f->height >> i;
		cp.dstDevice = (CUdeviceptr)f->data[i];
		cp.dstPitch = f->linesize[i];
		r = cu->cuMemcpy2D(&cp);
	}
	int unmap = cu->cuGraphicsUnmapResources(1, &g->resource, NULL);
	return r ? r : unmap;
}

// Go may move us between OS threads. Bind and release both contexts
// within this call and always unmap before the next GL write.
static int grab_gl(AVCodecContext *c, AVFrame *f, AVFrame *cpu, uint64_t generation, int slot, int fd,
				   uint64_t bytes, int bgra) {
	av_frame_unref(f);
	int r = av_hwframe_get_buffer(c->hw_frames_ctx, f, 0);
	if (r < 0)
		return r;
	if (cpu)
		return av_hwframe_transfer_data(f, cpu, 0);
	nvgl *g = ((AVHWFramesContext *)c->hw_frames_ctx->data)->user_opaque;
	Display *d = g->d;
	if (!glXMakeCurrent(d, g->surface, g->gl))
		return -1;
	// XSync confirms request delivery, but the GPU may still be drawing.
	glUniform3i(glGetUniformLocation(g->program, "source"), generation ? f->width : 0, f->height, bgra);
	if (generation) {
		if (vkgl_bind(&g->vk[slot], generation, fd, bytes)) {
			glXMakeCurrent(d, None, NULL);
			return -3;
		}
		glMemoryBarrier(GL_SHADER_STORAGE_BARRIER_BIT);
	} else {
		glXWaitX();
		g->bind(d, g->view, GLX_FRONT_LEFT_EXT, NULL);
	}
	glDispatchCompute((f->width + 31) / 32, (f->height + 31) / 32, 1);
	glMemoryBarrier(GL_SHADER_IMAGE_ACCESS_BARRIER_BIT);
	if (!generation)
		g->release(d, g->view, GLX_FRONT_LEFT_EXT);
	r = -2;
	if (glGetError() == GL_NO_ERROR && !g->cu->cuCtxPushCurrent(g->ctx)) {
		CUcontext prev;
		r = copy_cuda(g, f, c->sw_pix_fmt == AV_PIX_FMT_P010LE);
		g->cu->cuCtxPopCurrent(&prev);
	}
	glXMakeCurrent(d, None, NULL);
	return r;
}
