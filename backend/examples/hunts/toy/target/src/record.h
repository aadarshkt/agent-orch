#ifndef TOY_RECORD_H
#define TOY_RECORD_H

#include <stddef.h>
#include <stdint.h>

#define TOY_MAGIC "TOY1"
#define REC_DATA_MAX 256
#define NAME_MAX_LEN 64

enum rec_type {
    REC_DATA = 1,
    REC_NAME = 2,
};

struct record {
    uint8_t type;
    uint16_t len;
    uint8_t data[REC_DATA_MAX];
};

struct toy_ctx {
    char name[NAME_MAX_LEN];
    size_t records;
    size_t bytes;
};

int parse_record(const uint8_t *buf, size_t avail, struct record *rec, size_t *consumed);
int parse_file(const uint8_t *buf, size_t size, struct toy_ctx *ctx);
int set_name(struct toy_ctx *ctx, const char *name);

#endif
