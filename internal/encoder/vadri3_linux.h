#include <va/va_drmcommon.h>
#include <va/va_vpp.h>
#include <xcb/dri3.h>

// Import an Xorg depth-24 pixmap with its actual DRM format modifier.
// Refuse multi-plane layouts rather than guessing how auxiliary planes map.
static VAStatus import_pixmap(vaenc *e, uint32_t pix) {
	int screen;
	xcb_connection_t *conn = xcb_connect(NULL, &screen);
	if (!conn || xcb_connection_has_error(conn)) {
		if (conn) xcb_disconnect(conn);
		return VA_STATUS_ERROR_OPERATION_FAILED;
	}
	VAStatus status = VA_STATUS_ERROR_UNSUPPORTED_MEMORY_TYPE;
	xcb_dri3_query_version_reply_t *version =
		xcb_dri3_query_version_reply(conn, xcb_dri3_query_version(conn, 1, 2), NULL);
	if (!version || version->major_version != 1 || version->minor_version < 2) goto done;
	xcb_dri3_buffers_from_pixmap_reply_t *r =
		xcb_dri3_buffers_from_pixmap_reply(conn, xcb_dri3_buffers_from_pixmap(conn, pix), NULL);
	if (!r) goto done;
	int *fds = xcb_dri3_buffers_from_pixmap_reply_fds(conn, r);
	if (r->nfd == 1 && r->depth == 24 && r->bpp == 32 && r->width == e->w && r->height == e->h) {
		off_t size = lseek(fds[0], 0, SEEK_END);
		if (size > 0 && size <= UINT32_MAX) {
			VADRMPRIMESurfaceDescriptor desc = {
				.fourcc = VA_FOURCC_BGRX,
				.width = r->width,
				.height = r->height,
				.num_objects = 1,
				.objects = {{.fd = fds[0], .size = size, .drm_format_modifier = r->modifier}},
				.num_layers = 1,
				.layers = {{.drm_format = VA_FOURCC('X', 'R', '2', '4'),
							.num_planes = 1,
							.pitch = {*xcb_dri3_buffers_from_pixmap_strides(r)},
							.offset = {*xcb_dri3_buffers_from_pixmap_offsets(r)}}}};
			VASurfaceAttrib attrs[] = {{.type = VASurfaceAttribMemoryType,
										.flags = VA_SURFACE_ATTRIB_SETTABLE,
										.value = {.type = VAGenericValueTypeInteger,
												  .value.i = VA_SURFACE_ATTRIB_MEM_TYPE_DRM_PRIME_2}},
									   {.type = VASurfaceAttribExternalBufferDescriptor,
										.flags = VA_SURFACE_ATTRIB_SETTABLE,
										.value = {.type = VAGenericValueTypePointer, .value.p = &desc}}};
			status = va.CreateSurfaces(e->dpy, VA_RT_FORMAT_RGB32, e->w, e->h, &e->rgb, 1, attrs, 2);
		}
	}
	for (int i = 0; i < r->nfd; i++)
		close(fds[i]);
	free(r);
done:
	free(version);
	xcb_disconnect(conn);
	return status;
}

static int open_vpp(vaenc *e, uint32_t pix) {
	CHECK(import_pixmap(e, pix), "DRI3 pixmap import");
	CHECK(va.CreateConfig(e->dpy, VAProfileNone, VAEntrypointVideoProc, NULL, 0, &e->vpp_cfg),
		  "VPP config");
	CHECK(va.CreateContext(e->dpy, e->vpp_cfg, e->cw, e->ch, VA_PROGRESSIVE, &e->input, 1, &e->vpp),
		  "VPP context");
	return 0;
}

// Run color conversion into the same NV12 surface used by the encoder.
// Keep the visible area separate from the codec-aligned surface size.
static int convert_vpp(vaenc *e) {
	VARectangle visible = {0, 0, e->w, e->h};
	VAProcPipelineParameterBuffer params = {
		.surface = e->rgb,
		.surface_region = &visible,
		.output_region = &visible,
		.surface_color_standard = VAProcColorStandardSRGB,
		.output_color_standard = VAProcColorStandardBT709,
		.input_color_properties.color_range = VA_SOURCE_RANGE_FULL,
		.output_color_properties.color_range = VA_SOURCE_RANGE_REDUCED,
	};
	VABufferID buffer;
	CHECK(va.CreateBuffer(e->dpy, e->vpp, VAProcPipelineParameterBufferType, sizeof(params), 1, &params,
						  &buffer),
		  "VPP parameters");
	VAStatus status = va.BeginPicture(e->dpy, e->vpp, e->input);
	if (status == VA_STATUS_SUCCESS) {
		status = va.RenderPicture(e->dpy, e->vpp, &buffer, 1);
		VAStatus end = va.EndPicture(e->dpy, e->vpp);
		if (status == VA_STATUS_SUCCESS) status = end;
	}
	va.DestroyBuffer(e->dpy, buffer);
	CHECK(status, "VPP conversion");
	CHECK(va.SyncSurface(e->dpy, e->input), "VPP sync");
	return 0;
}
