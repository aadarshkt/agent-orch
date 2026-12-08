#include <stdlib.h>
#include <string.h>

#include "record.h"

/*
 * Reads one record: a type byte, a little-endian 16-bit payload length,
 * then the payload itself.
 */
int parse_record(const uint8_t *buf, size_t avail, struct record *rec, size_t *consumed)
{
    if (avail < 3)
        return -1;
    rec->type = buf[0];
    rec->len = (uint16_t)(buf[1] | (buf[2] << 8));
    if ((size_t)rec->len > avail - 3)
        return -1;
    memcpy(rec->data, buf + 3, rec->len);
    *consumed = 3 + (size_t)rec->len;
    return 0;
}

/*
 * A file is the magic "TOY1" followed by records until the end.
 */
int parse_file(const uint8_t *buf, size_t size, struct toy_ctx *ctx)
{
    struct record *rec;
    size_t off = 4;
    size_t used = 0;

    if (size < 4 || memcmp(buf, TOY_MAGIC, 4) != 0)
        return -1;
    rec = malloc(sizeof(*rec));
    if (rec == NULL)
        return -1;
    while (off < size) {
        if (parse_record(buf + off, size - off, rec, &used) != 0)
            goto fail;
        if (rec->type == REC_NAME) {
            char name[NAME_MAX_LEN * 2];
            size_t n = rec->len < sizeof(name) - 1 ? rec->len : sizeof(name) - 1;

            memcpy(name, rec->data, n);
            name[n] = '\0';
            if (set_name(ctx, name) != 0)
                goto fail;
        }
        ctx->records++;
        ctx->bytes += rec->len;
        off += used;
    }
    free(rec);
    return 0;

fail:
    free(rec);
    return -1;
}
