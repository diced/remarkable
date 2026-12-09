// Stand-in for framebuffer-spy, loaded only by the isolated Qt screenshot test.
#include <stdbool.h>
#include <stdint.h>
struct FramebufferConfig { void *address; int width, height, type, bytesPerLine; bool requiresReload; };
static uint32_t pixels[1404 * 1872];
static bool needsReload;
void setReload(bool value) { needsReload = value; }
void presentPanel(bool open) {
    uint32_t color = open ? 0 : 0x23ff0000;
    if (pixels[0] == color) return;
    for (unsigned i = 0; i < sizeof(pixels) / sizeof(*pixels); ++i) pixels[i] = color;
}
struct FramebufferConfig getFramebufferConfig(void) {
    return (struct FramebufferConfig){pixels, 1404, 1872, 2, 5616, needsReload};
}
