#include "io.h"
// The client emits a restricted integer expression in postfix order.
static I parseInt(void){
    int neg=peek()=='-';
    pos+=neg;
    U x=number();
    check(x<=9223372036854775807ULL);
    return neg?-(I)x:(I)x;
}
void _start(void){
    readInput();
    int count=0;
    char op[128];
    I constant[128],stack[128];
    while(peek()!=';'){
        check(count<128 && pos<len);
        char c=src[pos++];
        op[count]=c;
        if(c=='c') constant[count]=parseInt();
        count++;
    }
    pos++;
    while(peek()){
        I x=parseInt();int top=0;
        for(int i=0;i<count;i++){
            char c=op[i];
            if(c=='x'||c=='c'){stack[top++]=c=='x'?x:constant[i];continue;}
            check(top>=2);I b=stack[--top],a=stack[top-1],r;
            if(c=='+') check(!__builtin_add_overflow(a,b,&r));
            else if(c=='-')check(!__builtin_sub_overflow(a,b,&r));
            else if(c=='*'){
                U ua=a<0?0ULL-(U)a:(U)a, ub=b<0?0ULL-(U)b:(U)b;
                U limit=9223372036854775807ULL+((a<0)!=(b<0));
                if(ua)check(ub<=limit/ua);
                r=(I)((U)a*(U)b);
            }
            else __builtin_trap();
            stack[top-1]=r;
        }
        check(top==1);
        integer(stack[0]);
    }
    flush();
}

