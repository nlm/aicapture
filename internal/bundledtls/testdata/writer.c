// Stands in for a program with a TLS library: "SSL_write" of a file's content.
#include <fcntl.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/stat.h>

__attribute__((noinline)) int fake_write(void *ssl, const void *buf, int num)
{
	__asm__ volatile("" : : "r"(ssl), "r"(buf));
	return num;
}

__attribute__((noinline)) int fake_read(void *ssl, void *buf, int num)
{
	__asm__ volatile("" : : "r"(ssl), "r"(buf));
	return num - 1;
}

int main(int argc, char **argv)
{
	struct stat st;
	int fd = open(argv[1], O_RDONLY);
	char *mapped, *copy;

	if (argc != 3 || fd < 0 || fstat(fd, &st))
		return 1;
	mapped = mmap(NULL, st.st_size, PROT_READ, MAP_PRIVATE, fd, 0);
	if (mapped == MAP_FAILED)
		return 1;
	if (!strcmp(argv[2], "absent")) { /* like memory that was swapped out */
		madvise(mapped, st.st_size, MADV_RANDOM);
		return fake_write((void *)0x1234, mapped, st.st_size) != st.st_size;
	}
	copy = malloc(st.st_size);
	memcpy(copy, mapped, st.st_size);
	return fake_write((void *)0x1234, copy, st.st_size) != st.st_size;
}
