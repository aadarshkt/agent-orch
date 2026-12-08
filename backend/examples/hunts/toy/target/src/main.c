#include <stdio.h>
#include <stdlib.h>

#include "record.h"

#define MAX_FILE (1 << 20)

static uint8_t *read_file(const char *path, size_t *size)
{
    FILE *f = fopen(path, "rb");
    uint8_t *buf;

    if (f == NULL)
        return NULL;
    buf = malloc(MAX_FILE);
    if (buf == NULL) {
        fclose(f);
        return NULL;
    }
    *size = fread(buf, 1, MAX_FILE, f);
    fclose(f);
    return buf;
}

int main(int argc, char **argv)
{
    struct toy_ctx ctx = {0};
    size_t size = 0;
    uint8_t *buf;

    if (argc != 2) {
        fprintf(stderr, "usage: toyparse <file>\n");
        return 2;
    }
    buf = read_file(argv[1], &size);
    if (buf == NULL) {
        perror(argv[1]);
        return 2;
    }
    if (parse_file(buf, size, &ctx) != 0) {
        fprintf(stderr, "toyparse: invalid file\n");
        free(buf);
        return 1;
    }
    printf("name=%s records=%zu bytes=%zu\n", ctx.name, ctx.records, ctx.bytes);
    free(buf);
    return 0;
}
