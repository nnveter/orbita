// Minimal WASI Preview 1 text I/O. No libc or host filesystem required.
typedef unsigned long long U;
typedef long long I;
typedef unsigned int Size;
typedef struct { char *ptr; Size len; } Buf;
#define WASI(fn) __attribute__((import_module("wasi_snapshot_preview1"), import_name(#fn)))
WASI(fd_read) int fd_read(int,Buf*,int,Size*);
WASI(fd_write) int fd_write(int,Buf*,int,Size*);
static char src[65537],dst[65536];
static Size pos,len,out;
static void check(int ok){ if (!ok) __builtin_trap(); }
static void readInput(void){
    Size n;
    do{
        Buf b={src+len,65536-len};
        check(!fd_read(0,&b,1,&n));
        len+=n;
    }while(n && len<65536);
}
static char peek(void){
    while(pos<len && src[pos]<=' ') pos++;
    return src[pos];
}
static U number(void){
    U x=0; char c=peek();
    check(c>='0'&&c<='9');
    while(src[pos]>='0'&&src[pos]<='9'){
        Size d=src[pos++]-'0';
        check(x<=(~0ULL-d)/10);
        x=x*10+d;
    }
    return x;
}
static void put(char c){check(out<sizeof(dst));dst[out++]=c;}
static void integer(I v){
    if(v<0)put('-');
    U u=v<0?0ULL-(U)v:(U)v;
    char digits[20]; Size n=0;
    do{digits[n++]='0'+u%10;u/=10;}while(u);
    while(n)put(digits[--n]);
    put('\n');
}
static void flush(void){
    Size sent=0,n;
    while(sent<out){
        Buf b={dst+sent,out-sent};
        check(!fd_write(1,&b,1,&n)&&n);
        sent+=n;
    }
}
