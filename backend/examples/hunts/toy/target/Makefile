CC ?= cc
CFLAGS ?= -O1 -g
SRC = src/main.c src/record.c src/name.c

toyparse: $(SRC) src/record.h
	$(CC) $(CFLAGS) -o $@ $(SRC)

clean:
	rm -f toyparse

.PHONY: clean
