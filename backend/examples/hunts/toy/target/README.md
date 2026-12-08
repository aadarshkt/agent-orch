# toyparse

Parses TOY1 record files: the magic `TOY1`, then records of a type byte, a
little-endian 16-bit length and that many payload bytes. A type 2 record
sets the file's name.

    make && ./toyparse file.toy
