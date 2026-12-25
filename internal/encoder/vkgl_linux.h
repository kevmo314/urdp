// Import each of the layer's dedicated Vulkan buffers once per connection. The
// producer waits for the next capture request before overwriting a frame.
#include <unistd.h>
typedef struct {
    GLuint mem, buf;
    uint64_t generation;
} vkgl;
static int vkgl_bind(vkgl *v, uint64_t generation, int fd, size_t size) {
    if (v->generation == generation) {
        glBindBufferBase(GL_SHADER_STORAGE_BUFFER, 1, v->buf);
        return 0;
    }
    PFNGLCREATEMEMORYOBJECTSEXTPROC create =
        (void *)glXGetProcAddress((GLubyte *)"glCreateMemoryObjectsEXT");
    PFNGLDELETEMEMORYOBJECTSEXTPROC drop =
        (void *)glXGetProcAddress((GLubyte *)"glDeleteMemoryObjectsEXT");
    PFNGLMEMORYOBJECTPARAMETERIVEXTPROC param =
        (void *)glXGetProcAddress((GLubyte *)"glMemoryObjectParameterivEXT");
    PFNGLIMPORTMEMORYFDEXTPROC importfd = (void *)glXGetProcAddress((GLubyte *)"glImportMemoryFdEXT");
    PFNGLBUFFERSTORAGEMEMEXTPROC storage =
        (void *)glXGetProcAddress((GLubyte *)"glBufferStorageMemEXT");
    if (!create || !drop || !param || !importfd || !storage)
        return -1;
    int copy = dup(fd);
    if (copy < 0)
        return -1;
    if (v->buf)
        glDeleteBuffers(1, &v->buf);
    if (v->mem)
        drop(1, &v->mem);
    create(1, &v->mem);
    GLint dedicated = GL_TRUE;
    param(v->mem, GL_DEDICATED_MEMORY_OBJECT_EXT, &dedicated);
    importfd(v->mem, size, GL_HANDLE_TYPE_OPAQUE_FD_EXT, copy);
    glGenBuffers(1, &v->buf);
    glBindBuffer(GL_SHADER_STORAGE_BUFFER, v->buf);
    storage(GL_SHADER_STORAGE_BUFFER, size, v->mem, 0);
    glBindBufferBase(GL_SHADER_STORAGE_BUFFER, 1, v->buf);
    if (glGetError() != GL_NO_ERROR)
        return -1;
    v->generation = generation;
    return 0;
}
