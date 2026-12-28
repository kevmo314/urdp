#include <d3dcompiler.h>

typedef struct {
  ID3D11ComputeShader *shaders[2];
} hdr_converter;

static void hdr_free(AVHWFramesContext *fc) {
  hdr_converter *hdr = fc->user_opaque;
  for (int i = 0; i < 2; i++)
    if (hdr->shaders[i])
      ID3D11ComputeShader_Release(hdr->shaders[i]);
  free(hdr);
}

static int hdr_init(AVHWFramesContext *fc, ID3D11Device *device,
                    const char *source) {
  hdr_converter *hdr = calloc(1, sizeof(*hdr));
  if (!hdr)
    return AVERROR(ENOMEM);
  fc->user_opaque = hdr;
  fc->free = hdr_free;
  for (int i = 0; i < 2; i++) {
    ID3DBlob *code = NULL, *errors = NULL;
    HRESULT hr = D3DCompile(source, strlen(source), NULL, NULL, NULL,
                            i ? "chroma" : "luma", "cs_5_0",
                            D3DCOMPILE_OPTIMIZATION_LEVEL3, 0, &code, &errors);
    if (errors) {
      fprintf(stderr, "%s\n", (char *)ID3D10Blob_GetBufferPointer(errors));
      ID3D10Blob_Release(errors);
    }
    if (FAILED(hr))
      return AVERROR(EINVAL);
    hr = ID3D11Device_CreateComputeShader(
        device, ID3D10Blob_GetBufferPointer(code),
        ID3D10Blob_GetBufferSize(code), NULL, &hdr->shaders[i]);
    ID3D10Blob_Release(code);
    if (FAILED(hr))
      return AVERROR(ENOSYS);
  }
  return 0;
}

// D3D11 treats writes to the two planes as conflicting. Bind one at a time.
// R32_UINT packs two P010 chroma words, with U in the low word.
static HRESULT hdr_convert(AVCodecContext *c, AVFrame *hw, void *texture,
                           int mip) {
  AVHWFramesContext *fc = (AVHWFramesContext *)c->hw_frames_ctx->data;
  AVD3D11VADeviceContext *d = fc->device_ctx->hwctx;
  ID3D11DeviceContext *ctx = d->device_context;
  hdr_converter *hdr = fc->user_opaque;
  D3D11_SHADER_RESOURCE_VIEW_DESC src = {0};
  src.Format = DXGI_FORMAT_R16G16B16A16_FLOAT;
  src.ViewDimension = D3D11_SRV_DIMENSION_TEXTURE2D;
  src.Texture2D.MostDetailedMip = mip;
  src.Texture2D.MipLevels = 1;
  ID3D11ShaderResourceView *input = NULL;
  HRESULT hr =
      ID3D11Device_CreateShaderResourceView(d->device, texture, &src, &input);
  if (FAILED(hr))
    return hr;
  d->lock(d->lock_ctx);
  ID3D11DeviceContext_CSSetShaderResources(ctx, 0, 1, &input);
  for (int i = 0; i < 2; i++) {
    D3D11_UNORDERED_ACCESS_VIEW_DESC dst = {0};
    dst.Format = i ? DXGI_FORMAT_R32_UINT : DXGI_FORMAT_R16_UINT;
    dst.ViewDimension = D3D11_UAV_DIMENSION_TEXTURE2D;
    ID3D11UnorderedAccessView *output = NULL;
    hr = ID3D11Device_CreateUnorderedAccessView(
        d->device, (ID3D11Resource *)hw->data[0], &dst, &output);
    if (FAILED(hr))
      break;
    ID3D11DeviceContext_CSSetShader(ctx, hdr->shaders[i], NULL, 0);
    ID3D11DeviceContext_CSSetUnorderedAccessViews(ctx, 0, 1, &output, NULL);
    ID3D11DeviceContext_Dispatch(ctx, ((c->width >> i) + 7) / 8,
                                 ((c->height >> i) + 7) / 8, 1);
    ID3D11UnorderedAccessView_Release(output);
    output = NULL;
    ID3D11DeviceContext_CSSetUnorderedAccessViews(ctx, 0, 1, &output, NULL);
  }
  ID3D11ShaderResourceView_Release(input);
  input = NULL;
  ID3D11DeviceContext_CSSetShaderResources(ctx, 0, 1, &input);
  ID3D11DeviceContext_CSSetShader(ctx, NULL, NULL, 0);
  d->unlock(d->lock_ctx);
  return hr;
}
