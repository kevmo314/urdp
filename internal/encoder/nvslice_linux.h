// NVENC incremental H.264 readback. The FFmpeg wrapper returns a complete
// packet, so use the driver directly with the same CUDA frame pool.
#include <unistd.h>
typedef struct {
	NvencFunctions *lib;
	NV_ENCODE_API_FUNCTION_LIST api;
	void *session;
	NV_ENC_CONFIG cfg;
	NV_ENC_INITIALIZE_PARAMS init;
	NV_ENC_CREATE_BITSTREAM_BUFFER out;
	NV_ENC_REGISTER_RESOURCE reg;
	NV_ENC_MAP_INPUT_RESOURCE map;
	uint32_t *offsets;
	uint32_t emitted;
} nv_slices;

static void slices_release(nv_slices *s) {
	if (s->map.mappedResource)
		s->api.nvEncUnmapInputResource(s->session, s->map.mappedResource);
	if (s->reg.registeredResource)
		s->api.nvEncUnregisterResource(s->session, s->reg.registeredResource);
	s->map = (NV_ENC_MAP_INPUT_RESOURCE){0};
	s->reg = (NV_ENC_REGISTER_RESOURCE){0};
}

static void slices_close(nv_slices *s) {
	if (!s)
		return;
	slices_release(s);
	if (s->out.bitstreamBuffer)
		s->api.nvEncDestroyBitstreamBuffer(s->session, s->out.bitstreamBuffer);
	if (s->session)
		s->api.nvEncDestroyEncoder(s->session);
	nvenc_free_functions(&s->lib);
	free(s->offsets);
	free(s);
}

#define NV_CHECK(expr)                                                                                  \
	do {                                                                                                \
		int result = (expr);                                                                            \
		if (result)                                                                                     \
			return result;                                                                              \
	} while (0)

static int slices_open(nv_slices *s, AVCodecContext *ctx, int fps, int keyint, int kbps) {
	nvgl *g = ((AVHWFramesContext *)ctx->hw_frames_ctx->data)->user_opaque;
	int w = ctx->width, h = ctx->height;
	s->offsets = calloc(((w + 15) / 16) * ((h + 15) / 16), sizeof(uint32_t));
	if (!s->offsets || nvenc_load_functions(&s->lib, NULL))
		return -1;
	s->api.version = NV_ENCODE_API_FUNCTION_LIST_VER;
	NV_CHECK(s->lib->NvEncodeAPICreateInstance(&s->api));
	NV_ENC_OPEN_ENCODE_SESSION_EX_PARAMS p = {.version = NV_ENC_OPEN_ENCODE_SESSION_EX_PARAMS_VER,
											  .deviceType = NV_ENC_DEVICE_TYPE_CUDA,
											  .device = g->ctx,
											  .apiVersion = NVENCAPI_VERSION};
	NV_CHECK(s->api.nvEncOpenEncodeSessionEx(&p, &s->session));
	NV_ENC_CAPS_PARAM cap = {.version = NV_ENC_CAPS_PARAM_VER,
							 .capsToQuery = NV_ENC_CAPS_SUPPORT_SUBFRAME_READBACK};
	int supported = 0;
	NV_CHECK(s->api.nvEncGetEncodeCaps(s->session, NV_ENC_CODEC_H264_GUID, &cap, &supported));
	if (!supported)
		return -2;
	NV_ENC_PRESET_CONFIG pc = {.version = NV_ENC_PRESET_CONFIG_VER,
							   .presetCfg.version = NV_ENC_CONFIG_VER};
	NV_CHECK(s->api.nvEncGetEncodePresetConfigEx(s->session, NV_ENC_CODEC_H264_GUID,
												 NV_ENC_PRESET_P1_GUID,
												 NV_ENC_TUNING_INFO_ULTRA_LOW_LATENCY, &pc));
	s->cfg = pc.presetCfg;
	NV_ENC_CONFIG *c = &s->cfg;
	c->gopLength = keyint;
	c->frameIntervalP = 1;
	c->profileGUID = NV_ENC_H264_PROFILE_BASELINE_GUID;
	c->rcParams.rateControlMode = NV_ENC_PARAMS_RC_CBR;
	c->rcParams.averageBitRate = kbps * 1000;
	c->rcParams.maxBitRate = kbps * 1000;
	c->rcParams.vbvBufferSize = kbps * 100;
	c->rcParams.zeroReorderDelay = 1;
	c->rcParams.multiPass = NV_ENC_MULTI_PASS_DISABLED;
	c->rcParams.enableLookahead = 0;
	NV_ENC_CONFIG_H264 *avc = &c->encodeCodecConfig.h264Config;
	avc->entropyCodingMode = NV_ENC_H264_ENTROPY_CODING_MODE_CAVLC;
	avc->repeatSPSPPS = 1;
	avc->idrPeriod = keyint;
	avc->sliceMode = 3;
	avc->sliceModeData = 8;
	avc->chromaFormatIDC = 1;
	avc->h264VUIParameters.videoSignalTypePresentFlag = 1;
	avc->h264VUIParameters.videoFormat = 5;
	avc->h264VUIParameters.colourDescriptionPresentFlag = 1;
	avc->h264VUIParameters.colourPrimaries = 1;
	avc->h264VUIParameters.transferCharacteristics = 1;
	avc->h264VUIParameters.colourMatrix = 1;
	s->init = (NV_ENC_INITIALIZE_PARAMS){.version = NV_ENC_INITIALIZE_PARAMS_VER,
										 .encodeGUID = NV_ENC_CODEC_H264_GUID,
										 .presetGUID = NV_ENC_PRESET_P1_GUID,
										 .tuningInfo = NV_ENC_TUNING_INFO_ULTRA_LOW_LATENCY,
										 .encodeWidth = w,
										 .encodeHeight = h,
										 .darWidth = w,
										 .darHeight = h,
										 .frameRateNum = fps,
										 .frameRateDen = 1,
										 .enablePTD = 1,
										 .enableSubFrameWrite = 1,
										 .reportSliceOffsets = 1,
										 .encodeConfig = c};
	NV_CHECK(s->api.nvEncInitializeEncoder(s->session, &s->init));
	s->out.version = NV_ENC_CREATE_BITSTREAM_BUFFER_VER;
	return s->api.nvEncCreateBitstreamBuffer(s->session, &s->out);
}

static int slices_rate(nv_slices *s, int kbps) {
	NV_ENC_CONFIG cfg = s->cfg;
	cfg.rcParams.averageBitRate = cfg.rcParams.maxBitRate = kbps * 1000;
	cfg.rcParams.vbvBufferSize = kbps * 100;
	NV_ENC_RECONFIGURE_PARAMS r = {.version = NV_ENC_RECONFIGURE_PARAMS_VER,
								   .reInitEncodeParams = s->init};
	r.reInitEncodeParams.encodeConfig = &cfg;
	NV_CHECK(s->api.nvEncReconfigureEncoder(s->session, &r));
	s->cfg = cfg;
	return 0;
}

static int slices_start(nv_slices *s, AVFrame *f, int64_t pts, int key) {
	s->emitted = 0;
	s->reg = (NV_ENC_REGISTER_RESOURCE){.version = NV_ENC_REGISTER_RESOURCE_VER,
										.resourceType = NV_ENC_INPUT_RESOURCE_TYPE_CUDADEVICEPTR,
										.width = f->width,
										.height = f->height,
										.pitch = f->linesize[0],
										.resourceToRegister = f->data[0],
										.bufferFormat = NV_ENC_BUFFER_FORMAT_NV12};
	NV_CHECK(s->api.nvEncRegisterResource(s->session, &s->reg));
	s->map = (NV_ENC_MAP_INPUT_RESOURCE){.version = NV_ENC_MAP_INPUT_RESOURCE_VER,
										 .registeredResource = s->reg.registeredResource};
	NV_CHECK(s->api.nvEncMapInputResource(s->session, &s->map));
	NV_ENC_PIC_PARAMS e = {.version = NV_ENC_PIC_PARAMS_VER,
						   .inputBuffer = s->map.mappedResource,
						   .outputBitstream = s->out.bitstreamBuffer,
						   .bufferFmt = NV_ENC_BUFFER_FORMAT_NV12,
						   .inputWidth = f->width,
						   .inputHeight = f->height,
						   .inputPitch = f->linesize[0],
						   .pictureStruct = NV_ENC_PIC_STRUCT_FRAME,
						   .inputTimeStamp = pts};
	if (key)
		e.encodePicFlags = NV_ENC_PIC_FLAG_FORCEIDR | NV_ENC_PIC_FLAG_OUTPUT_SPSPPS;
	e.codecPicParams.h264PicParams.sliceMode = 3;
	e.codecPicParams.h264PicParams.sliceModeData = s->cfg.encodeCodecConfig.h264Config.sliceModeData;
	return s->api.nvEncEncodePicture(s->session, &e);
}

// Readback is cumulative. Wait for a complete NAL, skipping headers until
// the first slice is ready. Return with the bitstream locked for copying.
static int slices_next(nv_slices *s, NV_ENC_LOCK_BITSTREAM *out) {
	for (int tries = 0; tries < 500; tries++) {
		*out = (NV_ENC_LOCK_BITSTREAM){.version = NV_ENC_LOCK_BITSTREAM_VER,
									   .outputBitstream = s->out.bitstreamBuffer,
									   .sliceOffsets = s->offsets,
									   .doNotWait = 1};
		int r = s->api.nvEncLockBitstream(s->session, out);
		if (!r) {
			// Byte count can advance before numSlices. Bound partial output
			// by the next NAL offset, reserving the tail for the RTP marker.
			uint32_t count = out->numSlices;
			uint32_t total = s->cfg.encodeCodecConfig.h264Config.sliceModeData;
			if (count >= 2 && count <= total) {
				uint32_t end = count == total ? out->bitstreamSizeInBytes : s->offsets[count - 1];
				if (end > s->emitted && end <= out->bitstreamSizeInBytes) {
					out->bitstreamSizeInBytes = end;
					return 0;
				}
			}
			NV_CHECK(s->api.nvEncUnlockBitstream(s->session, s->out.bitstreamBuffer));
		} else if (r != NV_ENC_ERR_LOCK_BUSY)
			return r;
		usleep(40);
	}
	return -3;
}
static int slices_unlock(nv_slices *s) {
	return s->api.nvEncUnlockBitstream(s->session, s->out.bitstreamBuffer);
}
#undef NV_CHECK
static int slices_last(nv_slices *s, NV_ENC_LOCK_BITSTREAM *out) {
	return out->numSlices == s->cfg.encodeCodecConfig.h264Config.sliceModeData;
}
