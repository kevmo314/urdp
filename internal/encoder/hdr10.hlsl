// Windows scRGB is linear Rec.709 RGB, where 1.0 is 80 cd/m².
// Convert gamut before clipping so negative scRGB can carry wide colors.
Texture2D<float4> desktop : register(t0);
RWTexture2D<uint> plane : register(u0);

float3 pq(uint2 xy) {
    float3 rgb = desktop.Load(int3(xy, 0)).rgb;
    float3 wide = mul(float3x3(
        0.627404, 0.329283, 0.043313,
        0.069097, 0.919540, 0.011363,
        0.016391, 0.088013, 0.895596), rgb);
    // ST 2084, with a 1000-nit output ceiling.
    float3 p = pow(clamp(wide * 0.008, 0.0, 0.1), 2610.0 / 16384.0);
    return pow((3424.0 / 4096.0 + (2413.0 / 128.0) * p) /
               (1.0 + (2392.0 / 128.0) * p), 2523.0 / 32.0);
}

float luma2020(float3 v) { return dot(v, float3(0.2627, 0.6780, 0.0593)); }

[numthreads(8,8,1)]
void luma(uint3 id : SV_DispatchThreadID) {
    uint w, h;
    plane.GetDimensions(w, h);
    if (id.x >= w || id.y >= h) return;
    plane[id.xy] = uint(round(64 + 876 * luma2020(pq(id.xy)))) << 6;
}

[numthreads(8,8,1)]
void chroma(uint3 id : SV_DispatchThreadID) {
    uint w, h;
    plane.GetDimensions(w, h);
    if (id.x >= w || id.y >= h) return;
    uint2 xy = 2 * id.xy;
    float3 v = (pq(xy) + pq(xy + uint2(1,0)) + pq(xy + uint2(0,1)) + pq(xy + 1)) * 0.25;
    float2 uv = (v.br - luma2020(v)) / float2(1.8814, 1.4746);
    uint2 codes = uint2(round(512 + 896 * uv));
    plane[id.xy] = (codes.x << 6) | (codes.y << 22);
}
