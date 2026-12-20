"""Square a small vector using the NVIDIA driver and standard Python."""
import ctypes as c
import json
import os
import sys

if os.getenv("CUDA_VISIBLE_DEVICES") != "0":
    sys.exit("Select the GPU option for this profile")
values = [float(x) for x in sys.stdin.read().split()]
if not 1 <= len(values) <= 1024:
    sys.exit("Expected 1 to 1024 numbers")
ptx = b"""
.version 7.0
.target sm_75
.address_size 64
.visible .entry squares(.param .u64 base) {
    .reg .b64 addr, offset;
    .reg .b32 idx;
    .reg .f32 x;
    ld.param.u64 addr, [base];
    mov.u32 idx, %tid.x;
    mul.wide.u32 offset, idx, 4;
    add.u64 addr, addr, offset;
    ld.global.f32 x, [addr];
    mul.rn.f32 x, x, x;
    st.global.f32 [addr], x;
    ret;
}
"""
driver = c.WinDLL("nvcuda.dll") if os.name == "nt" else c.CDLL("libcuda.so.1")
def call(name, *args):
    status = getattr(driver, name)(*args)
    if status:
        raise RuntimeError(f"{name} returned CUDA error {status}")

context, module, kernel, device = [c.c_void_p() for _ in range(4)]
array = (c.c_float * len(values))(*values)
size = c.c_size_t(c.sizeof(array))
call("cuInit", 0)
call("cuDevicePrimaryCtxRetain", c.byref(context), 0)
call("cuCtxSetCurrent", context)
call("cuModuleLoadData", c.byref(module), c.c_char_p(ptx))
call("cuModuleGetFunction", c.byref(kernel), module, b"squares")
call("cuMemAlloc_v2", c.byref(device), size)
call("cuMemcpyHtoD_v2", device, array, size)
params = (c.c_void_p * 1)(c.addressof(device))
call("cuLaunchKernel", kernel, 1, 1, 1, len(values), 1, 1, 0, None, params, None)
call("cuMemcpyDtoH_v2", array, device, size)
call("cuMemFree_v2", device)
call("cuModuleUnload", module)
print(json.dumps(list(array)))
