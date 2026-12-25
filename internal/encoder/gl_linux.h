// libGL is loaded on first use, so that urdp also starts where it is missing.
#define GL_FUNCS(X) \
	X(glBindBuffer) \
	X(glBindBufferBase) \
	X(glBindImageTexture) \
	X(glBindTexture) \
	X(glCreateShaderProgramv) \
	X(glDeleteBuffers) \
	X(glDispatchCompute) \
	X(glGenBuffers) \
	X(glGenTextures) \
	X(glGetError) \
	X(glGetIntegerv) \
	X(glGetProgramInfoLog) \
	X(glGetProgramiv) \
	X(glGetTexLevelParameteriv) \
	X(glGetUniformLocation) \
	X(glMemoryBarrier) \
	X(glTexParameteri) \
	X(glTexStorage2D) \
	X(glUniform1i) \
	X(glUniform3i) \
	X(glUseProgram) \
	X(glXChooseFBConfig) \
	X(glXCreateNewContext) \
	X(glXCreatePbuffer) \
	X(glXCreatePixmap) \
	X(glXDestroyContext) \
	X(glXDestroyPbuffer) \
	X(glXDestroyPixmap) \
	X(glXGetFBConfigAttrib) \
	X(glXGetProcAddress) \
	X(glXGetVisualFromFBConfig) \
	X(glXIsDirect) \
	X(glXMakeCurrent) \
	X(glXQueryDrawable) \
	X(glXQueryExtensionsString) \
	X(glXWaitX)

#define X(name) static __typeof__(name) *p_##name;
GL_FUNCS(X)
#undef X

static int gl_load(void) {
	void *lib = dlopen("libGL.so.1", RTLD_LAZY | RTLD_LOCAL);
	if (!lib) return -1;
#define X(name) \
	if (!(p_##name = (__typeof__(p_##name))dlsym(lib, #name))) return -1;
	GL_FUNCS(X)
#undef X
	return 0;
}

#define glBindBuffer p_glBindBuffer
#define glBindBufferBase p_glBindBufferBase
#define glBindImageTexture p_glBindImageTexture
#define glBindTexture p_glBindTexture
#define glCreateShaderProgramv p_glCreateShaderProgramv
#define glDeleteBuffers p_glDeleteBuffers
#define glDispatchCompute p_glDispatchCompute
#define glGenBuffers p_glGenBuffers
#define glGenTextures p_glGenTextures
#define glGetError p_glGetError
#define glGetIntegerv p_glGetIntegerv
#define glGetProgramInfoLog p_glGetProgramInfoLog
#define glGetProgramiv p_glGetProgramiv
#define glGetTexLevelParameteriv p_glGetTexLevelParameteriv
#define glGetUniformLocation p_glGetUniformLocation
#define glMemoryBarrier p_glMemoryBarrier
#define glTexParameteri p_glTexParameteri
#define glTexStorage2D p_glTexStorage2D
#define glUniform1i p_glUniform1i
#define glUniform3i p_glUniform3i
#define glUseProgram p_glUseProgram
#define glXChooseFBConfig p_glXChooseFBConfig
#define glXCreateNewContext p_glXCreateNewContext
#define glXCreatePbuffer p_glXCreatePbuffer
#define glXCreatePixmap p_glXCreatePixmap
#define glXDestroyContext p_glXDestroyContext
#define glXDestroyPbuffer p_glXDestroyPbuffer
#define glXDestroyPixmap p_glXDestroyPixmap
#define glXGetFBConfigAttrib p_glXGetFBConfigAttrib
#define glXGetProcAddress p_glXGetProcAddress
#define glXGetVisualFromFBConfig p_glXGetVisualFromFBConfig
#define glXIsDirect p_glXIsDirect
#define glXMakeCurrent p_glXMakeCurrent
#define glXQueryDrawable p_glXQueryDrawable
#define glXQueryExtensionsString p_glXQueryExtensionsString
#define glXWaitX p_glXWaitX
